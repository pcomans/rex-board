package repos

import "testing"

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/me/Vercel/vercel":       "Vercel-vercel",
		"/Users/me/src/vercel":          "src-vercel",
		"/private/tmp/rex-board-e2e.ab": "private-tmp-rex-board-e2e.ab",
	} {
		if got := Key("/Users/me", in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"First One":    "first-one",
		"First  One!":  "first-one",
		"--a--b--":     "a-b",
		"!!!":          "",
		"my/new-thing": "my/new-thing",
		"Café":         "caf",
		"bad..name":    "bad..name",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPRURL(t *testing.T) {
	for in, want := range map[string]bool{
		"https://github.com/o/r/pull/42":    true,
		"https://github.com/o/r/pull/42/":   true,
		"https://github.com/o/r/pull/x":     false,
		"https://github.com/o/r/issues/42":  false,
		"http://github.com/o/r/pull/42":     false,
		"https://github.com/o/r/pull/42/ab": false,
	} {
		if got := IsPRURL(in); got != want {
			t.Errorf("IsPRURL(%q) = %v", in, got)
		}
	}
	if o, r, n := PRParts("https://github.com/test-owner/prrepo/pull/44"); o != "test-owner" || r != "prrepo" || n != "44" {
		t.Errorf("PRParts = %q %q %q", o, r, n)
	}
}

func TestIsGitHubOrigin(t *testing.T) {
	for _, u := range []string{"https://github.com/Owner/Repo.git", "git@github.com:owner/repo", "ssh://git@github.com/owner/repo.git"} {
		if !IsGitHubOrigin(u, "owner", "repo") {
			t.Errorf("%s isn't owner/repo", u)
		}
	}
	if IsGitHubOrigin("https://github.com/owner/repo2", "owner", "repo") {
		t.Error("repo2 matched repo")
	}
}
