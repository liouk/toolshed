# glone

A TUI for browsing, cloning, and opening GitHub repos from your orgs.

Built with [Bubble Tea](https://github.com/charmbracelet/bubbletea).

## Install

```
go install github.com/liouk/toolshed/glone@latest
```

Or build from source:

```
cd glone && go build -o glone .
```

Requires:
- Go 1.25+
- [gh CLI](https://cli.github.com) (authenticated)

## GitHub authentication

`glone` uses the GitHub CLI for repository and pull request listing, cloning,
and browsing. Clones use SSH remotes, so ensure your GitHub SSH key is configured.
GitHub commands use `GLONE_GH_TOKEN` when nonempty, otherwise normal `gh`
authentication (`GH_TOKEN`, then `GITHUB_TOKEN`, then stored credentials).
The override applies only to `gh` subprocesses; editors and direct Git commands
keep the caller's environment.

For public repositories, a fine-grained PAT with public read access is sufficient:

```bash
export GH_TOKEN="fine-grained-token-with-public-read-access"
export GLONE_GH_TOKEN="$GH_TOKEN" # optional; falls back to normal gh auth
```

For selected private repositories, grant Metadata: read and Pull requests: read.
SSH cloning uses your SSH key. An unset or empty override preserves normal `gh`
authentication. The tools do not change stored credentials or global settings.

## Config

Create `~/.config/toolshed/glone/config.yaml`:

```yaml
editor: code                             # optional; auto-opens repos after clone
worktree_dir_template: "{{.clone_dir}}/{{.repo}}.wt/pr-{{.pr_num}}" # optional default
branch_worktree_dir_template: "{{.clone_dir}}/{{.repo}}.wt/branch-{{.branch}}"
orgs:
  - name: my-company
    clone_dir: ~/src/my-company          # repos clone to ~/src/my-company/<repo>
    worktree_dir_template: "{{.clone_dir}}/.worktrees/{{.repo}}/pr-{{.pr_num}}" # optional override
    exclude:                             # hide repos from the list
      - .github
      - old-project
  - name: my-username
    clone_dir: ~/src/personal            # original repos → ~/src/personal/<repo>
    fork_clone_dirs:                     # forks routed by parent org:
      my-company: ~/src/my-company-forks #   company forks → ~/src/my-company-forks/<repo>
                                         #   other forks → ~/src/personal/<repo> (default)
```

| Field | Required | Description |
|-------|----------|-------------|
| `editor` | no | Editor binary to open repos in after clone |
| `worktree_dir_template` | no | Default absolute Go template for PR worktrees; variables: `{{.clone_dir}}`, `{{.repo}}`, `{{.pr_num}}` |
| `branch_worktree_dir_template` | no | Default absolute Go template for branch worktrees. Variables: `{{.clone_dir}}`, `{{.repo}}`, `{{.branch}}`, `{{.source}}` |
| `orgs[].name` | yes | GitHub org or username |
| `orgs[].clone_dir` | yes | Directory to clone repos into (`<clone_dir>/<repo>`) |
| `orgs[].worktree_dir_template` | no | Override the global worktree template for this org |
| `orgs[].branch_worktree_dir_template` | no | Override the global branch worktree template for this org |
| `orgs[].fork_clone_dirs` | no | Map of parent org → clone dir for forked repos |
| `orgs[].exclude` | no | List of repo names to hide from the list |

## Usage

```
glone
```

If multiple orgs are configured, you'll first pick one (press `1`-`9`/`0` to quick-select). Then browse repos with fuzzy filtering.

### Keybindings

| Key | Action |
|-----|--------|
| *type* | Fuzzy filter repos |
| `enter` | Clone repo (or open if already cloned) |
| `ctrl+s` | Shallow clone (`--depth 1`) |
| `ctrl+o` | Open in browser |
| `ctrl+w` | List open pull requests and create a worktree |
| `ctrl+b` | List local and origin branches and create a worktree |
| `esc` / `ctrl+c` | Quit |

Already-cloned repos are marked with ✓ and `enter` opens them in the configured `editor`. After cloning, press enter to open it in the configured editor; otherwise the path is printed to stdout.
While a clone runs, glone shows the most recent 24 lines of clone output below its progress indicator.

`ctrl+w` lists the selected repository's open pull requests. Choose one to create a
worktree at the rendered `worktree_dir_template` (by default,
`<clone_dir>/<repo>.wt/pr-<pr-number>`), then press enter to open it in the configured
editor. The template has `{{.clone_dir}}` (including fork routing), `{{.repo}}`, and
`{{.pr_num}}` available and must render an absolute path. The repository must be
cloned first; glone offers to clone it before loading pull requests.

`ctrl+b` lists local branches and current branches on `origin`. For an uncloned
repository, glone offers to clone it first. Choose a branch and press enter to
create its worktree. If a local branch is already checked out, glone creates a
new local branch from its tip. Selecting an `origin` branch fetches its tip
and creates a local tracking branch. If that name is already in use, glone
chooses a name starting with `glone-branch-`. For single-branch clones, glone
adds a fetch mapping for the selected branch when needed.

Branch worktrees default to `<clone_dir>/<repo>.wt/branch-<branch>`. The
`branch_worktree_dir_template` must render an absolute path. In the template,
`{{.clone_dir}}` includes fork routing and `{{.branch}}` is the branch name
encoded as a single path component, for example `feature%2Flogin`. Include
`{{.source}}` (`local` or `origin`) in the template to give both versions of
a branch separate directories.

### Shell integration

`glone` prints the repo path to stdout on success, so you can:

```bash
cd "$(glone)"
```
