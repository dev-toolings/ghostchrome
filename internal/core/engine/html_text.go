package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/policy"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// HTMLText is source text, independent of the interactive tab and its refs.
type HTMLText struct {
	Page PageInfo `json:"page"`
	Text string   `json:"text"`
}

// ReadHTMLText fetches a single document without browser state or subresources.
// Check each redirect before following it, including the navigation budget.
func ReadHTMLText(ctx context.Context, rawURL, proxy string, rules *policy.Policy) (*HTMLText, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	check := func(u *url.URL) error {
		if u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("expected an absolute HTTP(S) URL without credentials")
		}
		return rules.AllowURL(u.String())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("invalid HTML URL")
	}
	if err := check(req.URL); err != nil {
		return nil, err
	}
	client, err := BuildHTTPClient(HTTPClientOpts{Proxy: proxy})
	if err != nil {
		return nil, errors.New("invalid HTTP proxy configuration")
	}
	defer client.CloseIdleConnections()
	redirect := client.CheckRedirect
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if err := redirect(next, via); err != nil {
			return err
		}
		return check(next.URL)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", defaultAcceptLanguage)
	start := time.Now()
	resp, err := client.Do(req) // #nosec G704 -- Operator-selected navigation subject to policy on every hop.
	if err != nil {
		if errors.Is(err, policy.ErrPolicyDenied) {
			return nil, policy.ErrPolicyDenied
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("HTML request failed")
	}
	defer resp.Body.Close()
	contentType := resp.Header.Get("Content-Type")
	if media, _, _ := mime.ParseMediaType(contentType); media != "text/html" {
		return nil, errors.New("expected a text/html response")
	}
	decoded, err := charset.NewReader(resp.Body, contentType)
	if err != nil {
		return nil, err
	}
	// Bound decompressed, decoded input. Do not silently report a partial page.
	input := &io.LimitedReader{R: decoded, N: 4<<20 + 1}
	result := &HTMLText{Page: PageInfo{URL: resp.Request.URL.String(), Status: resp.StatusCode}}
	if err := scanHTMLText(ctx, input, result); err != nil {
		return nil, err
	}
	if input.N == 0 {
		return nil, errors.New("HTML exceeds 4 MiB")
	}
	result.Page.TimeMs = time.Since(start).Milliseconds()
	return result, nil
}

// Consume source tokens in order without constructing a DOM. Count nested
// instances of the excluded element so its
// first matching descendant cannot reopen a hidden subtree.
func scanHTMLText(ctx context.Context, input io.Reader, result *HTMLText) error {
	z := html.NewTokenizer(input)
	var out strings.Builder
	var excluded string
	var depth int
	var title bool
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != io.EOF {
				return err
			}
			result.Text = strings.TrimSpace(out.String())
			return nil
		case html.TextToken:
			if depth != 0 {
				continue
			}
			if value := bytes.TrimSpace(z.Text()); len(value) != 0 {
				if title {
					if result.Page.Title == "" {
						result.Page.Title = string(value)
					}
				} else {
					out.Write(value)
					out.WriteByte('\n')
				}
			}
		case html.EndTagToken:
			if depth != 0 || title {
				name, _ := z.TagName()
				if depth != 0 && string(name) == excluded {
					depth--
				}
				if string(name) == "title" {
					title = false
				}
			}
		case html.StartTagToken:
			name, attrs := z.TagName()
			if depth != 0 {
				if string(name) == excluded {
					depth++
				}
				continue
			}
			switch atom.Lookup(name) {
			case atom.Title:
				title = true
			case atom.Script, atom.Style, atom.Template, atom.Noscript, atom.Iframe:
				excluded, depth = string(name), 1
			case atom.Area, atom.Base, atom.Br, atom.Col, atom.Embed, atom.Hr, atom.Img,
				atom.Input, atom.Link, atom.Meta, atom.Param, atom.Source, atom.Track, atom.Wbr:
				// Void elements have no content to hide.
			default:
				for attrs {
					key, value, more := z.TagAttr()
					if string(key) == "hidden" || (string(key) == "aria-hidden" && bytes.EqualFold(value, []byte("true"))) {
						excluded, depth = string(name), 1
						break
					}
					attrs = more
				}
			}
		}
	}
}
