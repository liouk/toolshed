package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGHTokenOverride(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' \"${GH_TOKEN-unset}\" \"${GITHUB_TOKEN-unset}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, override, normal, want string
	}{
		{"override", "glone-token", "default-token", "glone-token"},
		{"empty override", "", "default-token", "default-token"},
		{"github fallback", "", "", "unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GLONE_GH_TOKEN", tc.override)
			t.Setenv("GH_TOKEN", tc.normal)
			if tc.normal == "" {
				if err := os.Unsetenv("GH_TOKEN"); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GITHUB_TOKEN", "github-fallback")
			out, err := ghCommand("repo", "list").Output()
			if err != nil {
				t.Fatal(err)
			}
			if got, want := strings.TrimSpace(string(out)), tc.want+"\ngithub-fallback"; got != want {
				t.Fatalf("child tokens = %q, want %q", got, want)
			}
			if got := os.Getenv("GH_TOKEN"); got != tc.normal {
				t.Fatal("override changed the parent environment")
			}
		})
	}
}

func TestIsRepoCloned(t *testing.T) {
	cloneDir := t.TempDir()

	if err := os.Mkdir(filepath.Join(cloneDir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isRepoCloned(cloneDir, "empty") {
		t.Fatal("plain directory reported as cloned")
	}

	if err := os.MkdirAll(filepath.Join(cloneDir, "repository", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !isRepoCloned(cloneDir, "repository") {
		t.Fatal("repository with .git directory not reported as cloned")
	}

	worktree := filepath.Join(cloneDir, "worktree")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: /tmp/shared/.git/worktrees/worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !isRepoCloned(cloneDir, "worktree") {
		t.Fatal("worktree with .git file not reported as cloned")
	}
}

func TestSplitProgressLines(t *testing.T) {
	advance, token, err := splitProgressLines([]byte("Receiving objects: 42%\rnext"), false)
	if err != nil {
		t.Fatal(err)
	}
	if advance != len("Receiving objects: 42%\r") {
		t.Fatalf("advance = %d", advance)
	}
	if string(token) != "Receiving objects: 42%\r" {
		t.Fatalf("token = %q", token)
	}
}

func TestGitHubURLToSSH(t *testing.T) {
	if got := githubURLToSSH("https://github.com/openshift/origin"); got != "git@github.com:openshift/origin.git" {
		t.Fatalf("GitHub HTTPS URL became %q", got)
	}
	if got := githubURLToSSH("git@gitlab.example:team/repository.git"); got != "git@gitlab.example:team/repository.git" {
		t.Fatalf("non-GitHub URL changed to %q", got)
	}
}
