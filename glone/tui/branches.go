package tui

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

const branchRefPrefix = "refs/heads/"
const originRefPrefix = "refs/remotes/origin/"

type branchItem struct {
	name   string
	origin bool
}

func (b branchItem) label() string {
	if b.origin {
		return "origin/" + b.name
	}
	return b.name
}

func (b branchItem) FilterValue() string { return b.label() }

func (b branchItem) render(selected bool) string {
	label := b.label()
	if selected {
		label = selectedStyle.Render(label)
	}
	if !b.origin {
		label += " " + dimStyle.Render("(local)")
	}
	return label
}

type branchesLoadedMsg struct {
	id       uint64
	branches []branchItem
	notice   string
	err      error
}

func (m Model) fetchBranches(item repoItem, id uint64) tea.Cmd {
	return func() tea.Msg {
		base := filepath.Join(m.cloneDirFor(item), item.name)
		locals, err := localBranches(base)
		if err != nil {
			return branchesLoadedMsg{id: id, err: err}
		}
		msg := branchesLoadedMsg{id: id}
		for name := range locals {
			msg.branches = append(msg.branches, branchItem{name: name})
		}

		out, err := branchGit(base, "ls-remote", "--refs", "origin", "refs/heads/*")
		if err != nil {
			if len(locals) == 0 {
				return branchesLoadedMsg{id: id, err: fmt.Errorf("could not list branches on origin: %w", err)}
			}
			msg.notice = "Could not list branches on origin. Showing local branches."
		}
		for line := range strings.SplitSeq(out, "\n") {
			_, ref, ok := strings.Cut(line, "\t")
			if ok && strings.HasPrefix(ref, branchRefPrefix) {
				msg.branches = append(msg.branches, branchItem{name: strings.TrimPrefix(ref, branchRefPrefix), origin: true})
			}
		}
		sort.Slice(msg.branches, func(i, j int) bool {
			left, right := msg.branches[i], msg.branches[j]
			if left.origin != right.origin {
				return !left.origin
			}
			return left.name < right.name
		})
		return msg
	}
}

// localBranches maps each local branch to whether it is checked out in a worktree.
func localBranches(base string) (map[string]bool, error) {
	out, err := branchGit(base, "for-each-ref",
		"--format=%(refname)%09%(if)%(worktreepath)%(then)yes%(end)", branchRefPrefix)
	if err != nil {
		return nil, fmt.Errorf("could not list local branches: %w", err)
	}
	branches := make(map[string]bool)
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		ref, status, ok := strings.Cut(line, "\t")
		if ok && strings.HasPrefix(ref, branchRefPrefix) {
			branches[strings.TrimPrefix(ref, branchRefPrefix)] = status == "yes"
		}
	}
	return branches, nil
}

func (m Model) createBranchWorktree(item repoItem, branch branchItem) tea.Cmd {
	return func() tea.Msg {
		base := filepath.Join(m.cloneDirFor(item), item.name)
		dest, err := m.branchWorktreeDirFor(item, branch)
		if err != nil {
			return cloneDoneMsg{err: err}
		}
		if err := checkWorktreeDestination(dest); err != nil {
			return cloneDoneMsg{err: err}
		}
		locals, err := localBranches(base)
		if err != nil {
			return cloneDoneMsg{err: err}
		}
		checkedOut, exists := locals[branch.name]
		if !branch.origin && !exists {
			return cloneDoneMsg{err: fmt.Errorf("local branch %q no longer exists", branch.name)}
		}

		localName := branch.name
		args := []string{"worktree", "add"}
		if checkedOut || (branch.origin && branchNameInUse(branch.name, locals)) {
			localName = availableWorktreeBranch(branch, locals)
		}
		switch {
		case branch.origin:
			remoteRef, err := fetchOriginBranch(base, branch.name)
			if err != nil {
				return cloneDoneMsg{err: err}
			}
			args = append(args, "--track", "-b", localName, "--", dest, remoteRef)
		case checkedOut:
			args = append(args, "--no-track", "-b", localName, "--", dest, branchRefPrefix+branch.name)
		default:
			args = append(args, "--", dest, branch.name)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return cloneDoneMsg{err: fmt.Errorf("could not create worktree directory: %w", err)}
		}
		if _, err := branchGit(base, args...); err != nil {
			return cloneDoneMsg{err: fmt.Errorf("could not create worktree for %s: %w", branch.label(), err)}
		}
		return cloneDoneMsg{
			path:       dest,
			repoName:   item.name,
			message:    fmt.Sprintf("created worktree for %s at %s", branch.label(), dest),
			openEditor: true,
		}
	}
}

func availableWorktreeBranch(branch branchItem, locals map[string]bool) string {
	// Encode slashes so fallback names for foo and foo/bar can coexist.
	prefix := "glone-branch-" + url.PathEscape(branch.name)
	candidate := prefix
	for n := 2; branchNameInUse(candidate, locals); n++ {
		candidate = fmt.Sprintf("%s-%d", prefix, n)
	}
	return candidate
}

func branchNameInUse(candidate string, locals map[string]bool) bool {
	for name := range locals {
		if name == candidate || strings.HasPrefix(name, candidate+"/") || strings.HasPrefix(candidate, name+"/") {
			return true
		}
	}
	return false
}

func fetchOriginBranch(base, name string) (string, error) {
	remoteRef := originRefPrefix + name
	refspec := branchRefPrefix + name + ":" + remoteRef
	if _, err := branchGit(base, "fetch", "--no-tags", "--no-prune", "--no-prune-tags", "--no-write-fetch-head", "--refmap=", "origin", "+"+refspec); err != nil {
		return "", fmt.Errorf("could not fetch origin/%s: %w", name, err)
	}

	// Single-branch clones need a fetch mapping for the new tracking branch.
	mappings, err := branchGit(base, "config", "--get-all", "remote.origin.fetch")
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || len(exitErr.Stderr) != 0 {
			return "", fmt.Errorf("could not read origin fetch configuration: %w", err)
		}
	}
	for mapping := range strings.SplitSeq(mappings, "\n") {
		switch strings.TrimPrefix(mapping, "+") {
		case branchRefPrefix + "*:" + originRefPrefix + "*", refspec:
			return remoteRef, nil
		}
	}
	if _, err := branchGit(base, "config", "--local", "--fixed-value", "--replace-all", "remote.origin.fetch", "+"+refspec, "+"+refspec); err != nil {
		return "", fmt.Errorf("could not configure tracking for origin/%s: %w", name, err)
	}
	return remoteRef, nil
}

func (m Model) branchWorktreeDirFor(item repoItem, branch branchItem) (string, error) {
	pattern := m.orgConfig(item.org).BranchWorktreeDirTemplate
	if pattern == "" {
		pattern = "{{.clone_dir}}/{{.repo}}.wt/branch-{{.branch}}"
	}
	source := "local"
	if branch.origin {
		source = "origin"
	}
	return renderWorktreeDir("branch_worktree_dir_template", pattern, map[string]any{
		"clone_dir": m.cloneDirFor(item),
		"repo":      item.name,
		"branch":    url.PathEscape(branch.name),
		"source":    source,
	})
}

func branchGit(base string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", base}, args...)...)
	out, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok && len(e.Stderr) != 0 {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(e.Stderr)))
	}
	return string(out), err
}
