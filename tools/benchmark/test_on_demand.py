"""Verify activation paths without installing an OS service or running Chrome."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from on_demand import activated


class ActivationPaths(unittest.TestCase):
    def test_runs_reuse_one_executable_but_never_the_same_home(self):
        homes, programs = [], set()

        def manage(argv, *, cwd, env, **_):
            program, command = argv
            programs.add(Path(program))
            self.assertEqual(env["HOME"], str(cwd))
            self.assertEqual(Path(env["TMPDIR"]), cwd)
            state = cwd / ".ghostchrome/on-demand"
            if command == "activate":
                state.mkdir(parents=True)
            elif command == "deactivate":
                state.rmdir()
            return json.dumps({"reason": "dormant" if state.exists() else "not-configured"})

        with tempfile.TemporaryDirectory() as work, patch("on_demand.subprocess.check_output", manage):
            binary = Path(work).resolve() / "ghostchrome-mcp"
            binary.write_bytes(b"fixture")
            binary.chmod(0o500)
            for _ in range(2):
                with activated(binary, None) as (home, _):
                    homes.append(home)
                    self.assertNotEqual(home, Path.home())
                self.assertFalse(home.exists())
            self.assertNotEqual(*homes)
            self.assertEqual(programs, {binary})
            self.assertEqual(binary.read_bytes(), b"fixture")
            self.assertEqual(binary.stat().st_mode & 0o777, 0o500)


if __name__ == "__main__":
    unittest.main()
