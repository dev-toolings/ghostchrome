package engine

import "testing"

func TestIsBlankTabURL(t *testing.T) {
	for url, want := range map[string]bool{
		"":                             true,
		"about:blank":                  true,
		"chrome://newtab/":             true,
		"chrome://new-tab-page/":       true,
		"about:blank#section":          false,
		"https://example.com/":         false,
		"data:text/html,<h1>page</h1>": false,
		"chrome://settings/":           false,
	} {
		if got := IsBlankTabURL(url); got != want {
			t.Errorf("IsBlankTabURL(%q) = %v, want %v", url, got, want)
		}
	}
	// Without a browser the answer is unknown, which callers treat as "leave it alone".
	if blank, err := (&Browser{}).OnlyBlankTabs(); err == nil || blank {
		t.Errorf("OnlyBlankTabs on an empty handle = %v, %v; want false and an error", blank, err)
	}
}
