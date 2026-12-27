package setup

import (
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

func requireDeactivated(paths Paths) error {
	_, err := os.Lstat(activation.Dir(paths.Home))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("run ghostchrome-mcp deactivate before changing the installation")
}

// Activate binds one per-user loopback endpoint. The socket manager holds
// the port while no worker exists. No clients are changed by default.
func Activate(home, binary string, clients []string) error {
	paths := PathsForHome(home)
	return withSetupLock(paths, func() error {
		dir := activation.Dir(home)
		if _, err := os.Lstat(dir); err == nil {
			info, _, err := activation.Load(home)
			if err != nil {
				return err
			}
			if info.Binary != binary || !slices.Equal(clients, info.Clients) {
				return requireDeactivated(paths)
			}
			_, err = registrations(paths, &info, false)
			return err
		}
		if os.Getenv("GHOSTCHROME_CONNECT") != "" || os.Getenv("GHOSTCHROME_PROFILE") != "" || os.Getenv("GHOSTCHROME_PROXY") != "" {
			return errors.New("on-demand MCP cannot use an attached browser, named profile or shell proxy")
		}
		if len(filepath.Join(dir, "control.sock")) >= 104 {
			return errors.New("home path too long for the control socket")
		}
		port, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		info := activation.Connection{URL: "http://" + port.Addr().String() + "/mcp", Label: "org.ghostchrome." + strings.ToLower(rand.Text()), Binary: binary, Clients: clients}
		defer port.Close()
		changes, err := registrations(paths, &info, true)
		if err != nil {
			return err
		}
		files, err := connectionFiles(home, info, rand.Text()+rand.Text())
		if err != nil {
			return err
		}
		if err = os.Mkdir(dir, 0700); err != nil {
			return err
		}
		for i, file := range files {
			if _, err = os.Lstat(file.path); !errors.Is(err, os.ErrNotExist) {
				return errors.Join(errors.New("refusing to overwrite an existing activation file"), removeFiles(dir, files[:i]))
			}
			if err = writeSetupAtomic(file.path, []byte(file.body), 0600); err != nil {
				return errors.Join(err, removeFiles(dir, files[:i]))
			}
		}
		_ = port.Close()
		if err = setSocket(info.Label, files, true); err != nil {
			return errors.Join(err, removeFiles(dir, files))
		}
		if err = applyRegistrations(changes, false); err != nil {
			if stopErr := setSocket(info.Label, files, false); stopErr != nil {
				return errors.Join(err, stopErr)
			}
			return errors.Join(err, removeFiles(dir, files))
		}
		return nil
	})
}

func removeFiles(dir string, files []serviceFile) error {
	var result error
	for _, file := range files {
		if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	return errors.Join(result, os.Remove(dir))
}

// Deactivate never terminates a running worker. While holding the same setup
// lock, a racing new worker refuses to start serving until setup finishes.
func Deactivate(home string) error {
	paths := PathsForHome(home)
	return withSetupLock(paths, func() error {
		info, _, err := activation.Load(home)
		if err != nil {
			return err
		}
		status, err := activation.Inspect(home, false)
		if err != nil {
			return err
		}
		if status.Reason != "dormant" {
			return errors.New("on-demand MCP is running; wait until dormant before deactivation")
		}
		files, err := serviceFilesForRemoval(home, info)
		if err != nil {
			return err
		}
		changes, err := registrations(paths, &info, false)
		if err != nil {
			return err
		}
		if err = applyRegistrations(changes, false); err != nil {
			return err
		}
		if err = setSocket(info.Label, files, false); err != nil {
			return errors.Join(err, applyRegistrations(changes, true))
		}
		return removeFiles(activation.Dir(home), files)
	})
}

func serviceFilesForRemoval(home string, info activation.Connection) ([]serviceFile, error) {
	files, err := connectionFiles(home, info, "")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err = setupCheckUnmanagedFile(f.path); err != nil {
			return nil, err
		}
	}
	dir := activation.Dir(home)
	for _, name := range []string{"status.json", "control.sock"} {
		path := filepath.Join(dir, name)
		if fi, err := os.Lstat(path); err == nil && (name == "status.json" && fi.Mode().IsRegular() || name == "control.sock" && fi.Mode()&os.ModeSocket != 0) {
			files = append(files, serviceFile{path, ""})
		}
	}
	return files, nil
}
