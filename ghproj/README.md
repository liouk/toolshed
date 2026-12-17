# ghproj

`ghproj` manages pull requests in one or more GitHub Projects (v2).

```text
ghproj
ghproj list
ghproj add [pr-reference]
ghproj config <owner> <project> [view-url]
ghproj config add <project> [view-url]
ghproj config remove <project>
```

## GitHub authentication

Repository/PR reads use normal `gh` authentication (`GH_TOKEN`, then
`GITHUB_TOKEN`, then stored credentials). Project commands, including project
GraphQL queries, use `GHPROJ_GH_TOKEN` when nonempty, otherwise the same normal
authentication. The override is scoped to the relevant subprocesses, including
commands launched by the progress spinner.

For public repositories and a personal project:

```bash
export GH_TOKEN="fine-grained-token-with-public-read-access"
export GH_PROJECT_TOKEN="classic-token-with-only-project-scope"
export GHPROJ_GH_TOKEN="$GH_PROJECT_TOKEN"
```

`GH_PROJECT_TOKEN` is a shell convenience; the tool reads `GHPROJ_GH_TOKEN`.
An unset or empty override preserves existing `gh` authentication. Fine-grained
PATs currently cannot access user-owned Projects. Project CLI commands may also
resolve PR metadata internally; project-only token compatibility still needs
verification against GitHub. The override does not change the token used by
those internal requests.

## Configuration

Configure projects in `~/.config/toolshed/ghproj/config.yaml`:

```yaml
owner: my-org
projects:
  - project: 5
    view_url: https://github.com/pulls/SSC_kgDOACmseA
    status_updates: true
    custom_field:
      name: Priority
      default: "P2 - Normal"
      shortcuts:
        0: "P0 - Urgent"
        1: "P1 - High"
        2: "P2 - Normal"
        3: "P3 - Low"
  - project: 6
```

The interactive UI displays projects in configuration order. Press `1` through
`9` to select the corresponding numbered card, or use `Tab` and `Shift+Tab` to
cycle through all projects. Menu actions apply to the selected project.

| Key | Action |
| --- | --- |
| `a` / `A` | Add one PR / paste multiple PR links |
| `c` | Clear closed and merged PRs |
| `r` | Select PRs to remove |
| `x` | Clear all PRs |
| `l` | List PRs |
| `v` | Open the PR view when `view_url` is configured |
| `p` | Open the project page |
| `m` | Move selected PRs to another configured project |
| `u` | Update PR statuses when enabled for the selected project |
| `q`, `esc`, `ctrl-c` | Quit |

Multiple pasted PR links may be comma-, space-, or newline-separated. Moving a
PR adds it to the destination before removing it from the selected source.

Set `status_updates: true` on a project to enable `u`. It scans the selected
project's PRs and updates the single-select `Status` field using the first
matching rule.

1. Set **Done** if the PR currently has the `lgtm` label.
2. Set **In progress** if you posted a comment in the PR conversation.
3. Leave the current status as-is otherwise.

The scan identifies you using normal `gh` authentication and uses the project's
**Done** and **In progress** options, matching option names regardless of case.
After the scan, the summary shows how many PRs moved to each status. Press
`Enter` or `q` to quit.

Each project may configure one `custom_field`. GitHub supplies its type and
available options dynamically. Single-select, text, number, and date fields are
supported; other types produce an error before adding anything.

After entering a PR link, select the field value on a separate screen. For a
single-select field, `default` sets the initial selection and optional `shortcuts`
map single digits to exact GitHub option names. Use `j`/`k` or arrow keys and
`Enter`, or press a configured digit to accept that option immediately. With no
default, the first option is highlighted. `Esc` or `Ctrl-C` cancels before adding
the PR. Defaults and shortcuts must match existing options.

Text, number, and date fields use an input prompt with the configured default;
dates must use `YYYY-MM-DD`. Shortcuts are only supported for single-select
fields. Batch adds prompt once and apply the chosen value to every PR. `ghproj add
[pr-reference]` also prompts when the project has a custom field. Moving PRs keeps
the existing move behavior without prompting for a field value.

Adding an item and setting its field are separate GitHub operations. If the field
update fails, the PR remains in the project and the command reports the failure.

Requires authenticated `gh`, `jq`, and `gum` for interactive use.

Run the local tests with `python3 -m unittest discover -s tests -v`. They use mocked
GitHub commands and temporary configuration files.
