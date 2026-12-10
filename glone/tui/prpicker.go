package tui

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type prItem struct {
	number int
	title  string
	author string
}

func (p prItem) FilterValue() string { return fmt.Sprintf("%d %s %s", p.number, p.title, p.author) }
func (p prItem) Title() string       { return fmt.Sprintf("#%d %s", p.number, p.title) }
func (p prItem) Description() string { return p.author }

func (p prItem) render(selected bool) string {
	label := fmt.Sprintf("#%-5d %s", p.number, p.title)
	if selected {
		label = selectedStyle.Render(label)
	}
	if p.author != "" {
		label += " " + dimStyle.Render("@"+p.author)
	}
	return label
}

type worktreeItem interface {
	list.Item
	render(selected bool) string
}

type worktreeDelegate struct{}

func (d worktreeDelegate) Height() int                             { return 1 }
func (d worktreeDelegate) Spacing() int                            { return 0 }
func (d worktreeDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }
func (d worktreeDelegate) Render(w io.Writer, m list.Model, index int, item list.Item) {
	fmt.Fprint(w, item.(worktreeItem).render(index == m.Index()))
}

type worktreePicker[T worktreeItem] struct {
	list       list.Model
	filter     textinput.Model
	allItems   []T
	spinner    spinner.Model
	loading    bool
	loadingMsg string
	heading    string
	notice     string
	selected   *T
}

func newPRPicker() worktreePicker[prItem] {
	return newWorktreePicker[prItem]("open pull requests")
}

func newWorktreePicker[T worktreeItem](heading string) worktreePicker[T] {
	s := spinner.New()
	s.Spinner = spinner.Dot
	l := list.New(nil, worktreeDelegate{}, 80, 20)
	l.SetShowTitle(false)
	l.SetShowStatusBar(true)
	l.SetShowHelp(false)
	l.SetFilteringEnabled(false)
	f := textinput.New()
	f.Prompt = "  Filter: "
	f.PromptStyle = dimStyle
	f.Focus()
	return worktreePicker[T]{
		list: l, filter: f, spinner: s, loading: true,
		heading: heading, loadingMsg: "Loading " + heading + "…",
	}
}

func (p worktreePicker[T]) Update(msg tea.Msg) (worktreePicker[T], tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if p.loading {
			return p, nil
		}
		switch msg.String() {
		case "enter":
			item, ok := p.list.SelectedItem().(T)
			if ok {
				p.selected = &item
			}
			return p, nil
		case "up", "ctrl+p", "down", "ctrl+n":
			p.list, _ = p.list.Update(msg)
			return p, nil
		}
		previous := p.filter.Value()
		p.filter, _ = p.filter.Update(msg)
		if p.filter.Value() != previous {
			p.applyFilter()
		}
		return p, nil
	case spinner.TickMsg:
		if p.loading {
			var cmd tea.Cmd
			p.spinner, cmd = p.spinner.Update(msg)
			return p, cmd
		}
	case tea.WindowSizeMsg:
		p.list.SetSize(msg.Width, msg.Height-4)
	}
	var cmd tea.Cmd
	p.list, cmd = p.list.Update(msg)
	return p, cmd
}

func (p *worktreePicker[T]) applyFilter() {
	query := strings.ToLower(p.filter.Value())
	items := make([]list.Item, 0, len(p.allItems))
	if query == "" {
		for _, item := range p.allItems {
			items = append(items, item)
		}
	} else {
		targets := make([]string, len(p.allItems))
		for i, item := range p.allItems {
			targets[i] = strings.ToLower(item.FilterValue())
		}
		for _, rank := range list.DefaultFilter(query, targets) {
			items = append(items, p.allItems[rank.Index])
		}
	}
	p.list.SetItems(items)
}

func (p worktreePicker[T]) View(repo repoItem) string {
	if p.loading {
		return fmt.Sprintf("\n  %s %s", p.spinner.View(), p.loadingMsg)
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(repo.org + "/" + repo.name + " " + p.heading))
	b.WriteString("\n")
	if p.notice != "" {
		b.WriteString(dimStyle.Render("  " + p.notice))
		b.WriteString("\n")
	}
	b.WriteString(p.filter.View())
	b.WriteString("\n")
	b.WriteString(p.list.View())
	b.WriteString("\n")
	b.WriteString(helpStyle.Render("  enter create worktree • esc back"))
	return b.String()
}
