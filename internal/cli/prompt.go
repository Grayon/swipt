package cli

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type promptOptions struct {
	device string
	team   string
}

func interactive(opts promptOptions) bool {
	return opts.device == "" && opts.team == "" && isTTY(os.Stdin) && isTTY(os.Stderr)
}

type choice[Value any] struct {
	key   string
	name  string
	short string
	value Value
}

func (c choice[Value]) id() string {
	if c.key != "" {
		return c.key
	}
	return c.name
}

func (c choice[Value]) answer() string {
	if c.short != "" {
		return c.short
	}
	return c.name
}

type choiceSnapshot[Value any] struct {
	choices    []choice[Value]
	loading    string
	autoSelect bool
}

type choiceStream[Value any] struct {
	current   func() choiceSnapshot[Value]
	subscribe func(listener func()) func()
}

func choose[Value any](ctx context.Context, opts promptOptions, message string, choices []choice[Value], failure error) (Value, error) {
	var zero Value
	if !interactive(opts) {
		return zero, failure
	}
	return selectStream(ctx, message, choiceStream[Value]{
		current: func() choiceSnapshot[Value] {
			return choiceSnapshot[Value]{choices: choices}
		},
		subscribe: func(func()) func() {
			return func() {}
		},
	})
}

const (
	choicePageSize = 7
	searchWindow   = 700 * time.Millisecond
)

var (
	promptMarkStyle   = lipgloss.NewStyle().Foreground(lipgloss.Blue)
	promptDoneStyle   = lipgloss.NewStyle().Foreground(lipgloss.Green)
	promptErrorStyle  = lipgloss.NewStyle().Foreground(lipgloss.Red)
	promptActiveStyle = lipgloss.NewStyle().Foreground(lipgloss.Cyan)
	promptBoldStyle   = lipgloss.NewStyle().Bold(true)
	promptFaintStyle  = lipgloss.NewStyle().Faint(true)
)

func runPrompt[Model tea.Model](ctx context.Context, model Model) (Model, error) {
	final, err := tea.NewProgram(model, tea.WithContext(ctx), tea.WithOutput(os.Stderr), tea.WithoutSignalHandler()).Run()
	if err != nil {
		return model, promptAborted{}
	}
	return final.(Model), nil
}

type (
	choicesChangedMsg struct{}
	searchExpiredMsg  struct{ generation int }
)

type selectModel[Value any] struct {
	message    string
	stream     choiceStream[Value]
	changes    <-chan struct{}
	closed     <-chan struct{}
	snapshot   choiceSnapshot[Value]
	spinner    spinner.Model
	activeKey  string
	interacted bool
	search     string
	generation int
	chosen     *choice[Value]
	aborted    bool
}

func (m *selectModel[Value]) awaitChange() tea.Msg {
	select {
	case <-m.changes:
		return choicesChangedMsg{}
	case <-m.closed:
		return nil
	}
}

func (m *selectModel[Value]) activeIndex() int {
	for i, item := range m.snapshot.choices {
		if item.id() == m.activeKey {
			return i
		}
	}
	return 0
}

func (m *selectModel[Value]) autoSelects() bool {
	return m.snapshot.autoSelect && m.snapshot.loading == "" && len(m.snapshot.choices) == 1 && !m.interacted
}

func (m *selectModel[Value]) Init() tea.Cmd {
	if m.autoSelects() {
		m.chosen = &m.snapshot.choices[0]
		return tea.Quit
	}
	return tea.Batch(m.awaitChange, m.spinner.Tick)
}

func (m *selectModel[Value]) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case choicesChangedMsg:
		m.snapshot = m.stream.current()
		if m.autoSelects() {
			m.chosen = &m.snapshot.choices[0]
			return m, tea.Quit
		}
		return m, m.awaitChange
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	case searchExpiredMsg:
		if msg.generation == m.generation {
			m.search = ""
		}
	case tea.KeyPressMsg:
		m.interacted = true
		items := m.snapshot.choices
		active := m.activeIndex()
		switch msg.String() {
		case "ctrl+c", "ctrl+d":
			m.aborted = true
			return m, tea.Quit
		case "enter":
			if len(items) > 0 {
				m.chosen = &items[active]
				return m, tea.Quit
			}
		case "up", "down":
			m.search = ""
			if len(items) > 1 {
				step := 1
				if msg.String() == "up" {
					step = len(items) - 1
				}
				m.activeKey = items[(active+step)%len(items)].id()
			}
		case "backspace":
			m.search = ""
		default:
			if msg.Text == "" {
				break
			}
			m.search += msg.Text
			m.generation++
			generation := m.generation
			expire := tea.Tick(searchWindow, func(time.Time) tea.Msg {
				return searchExpiredMsg{generation: generation}
			})
			if number, err := strconv.Atoi(m.search); err == nil && number >= 1 && number <= len(items) {
				m.activeKey = items[number-1].id()
				return m, expire
			}
			prefix := strings.ToLower(m.search)
			for _, item := range items {
				if strings.HasPrefix(strings.ToLower(item.name), prefix) {
					m.activeKey = item.id()
					break
				}
			}
			return m, expire
		}
	}
	return m, nil
}

func (m *selectModel[Value]) View() tea.View {
	if m.aborted {
		return tea.NewView("")
	}
	title := promptBoldStyle.Render(m.message)
	if m.chosen != nil {
		return tea.NewView(promptDoneStyle.Render("✔") + " " + title + " " + promptActiveStyle.Render(m.chosen.answer()) + "\n")
	}
	lines := []string{promptMarkStyle.Render("?") + " " + title}
	items := m.snapshot.choices
	active := m.activeIndex()
	first, count := 0, len(items)
	if count > choicePageSize {
		first, count = (active-choicePageSize/2+len(items))%len(items), choicePageSize
	}
	for offset := range count {
		index := (first + offset) % len(items)
		if index == active {
			lines = append(lines, promptActiveStyle.Render("❯ "+items[index].name))
		} else {
			lines = append(lines, "  "+items[index].name)
		}
	}
	if m.snapshot.loading != "" {
		lines = append(lines, "  "+m.spinner.View()+" "+promptFaintStyle.Render(m.snapshot.loading))
	}
	bullet := promptFaintStyle.Render(" • ")
	lines = append(lines, "",
		promptBoldStyle.Render("↑↓")+" "+promptFaintStyle.Render(t("output.navigate"))+bullet+
			promptBoldStyle.Render("⏎")+" "+promptFaintStyle.Render(t("output.select")))
	return tea.NewView(strings.Join(lines, "\n"))
}

func selectStream[Value any](ctx context.Context, message string, stream choiceStream[Value]) (Value, error) {
	changes := make(chan struct{}, 1)
	unsubscribe := stream.subscribe(func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	})
	defer unsubscribe()
	closed := make(chan struct{})
	defer close(closed)

	model := &selectModel[Value]{
		message:  message,
		stream:   stream,
		changes:  changes,
		closed:   closed,
		snapshot: stream.current(),
		spinner:  spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(promptActiveStyle)),
	}
	if len(model.snapshot.choices) > 0 {
		model.activeKey = model.snapshot.choices[0].id()
	}
	var zero Value
	model, err := runPrompt(ctx, model)
	if err != nil || model.aborted {
		return zero, promptAborted{}
	}
	return model.chosen.value, nil
}

type passwordModel struct {
	message  string
	validate func(string) string
	value    []rune
	problem  string
	done     bool
	aborted  bool
}

func (m *passwordModel) Init() tea.Cmd {
	return nil
}

func (m *passwordModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		m.problem = ""
		m.value = append(m.value, []rune(msg.Content)...)
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "ctrl+d":
			m.aborted = true
			return m, tea.Quit
		case "enter":
			if m.problem = m.validate(string(m.value)); m.problem != "" {
				return m, nil
			}
			m.done = true
			return m, tea.Quit
		case "backspace":
			if len(m.value) > 0 {
				m.value = m.value[:len(m.value)-1]
			}
		default:
			m.value = append(m.value, []rune(msg.Text)...)
		}
		m.problem = ""
	}
	return m, nil
}

func (m *passwordModel) View() tea.View {
	if m.aborted {
		return tea.NewView("")
	}
	title := promptBoldStyle.Render(m.message)
	if m.done {
		return tea.NewView(promptDoneStyle.Render("✔") + " " + title + "\n")
	}
	line := promptMarkStyle.Render("?") + " " + title + " " + promptFaintStyle.Render(t("passcode.masked"))
	if m.problem != "" {
		line += "\n" + promptErrorStyle.Render("❯ "+m.problem)
	}
	return tea.NewView(line)
}

func askPassword(ctx context.Context, message string, validate func(string) string) (string, error) {
	model, err := runPrompt(ctx, &passwordModel{message: message, validate: validate})
	if err != nil || model.aborted {
		return "", promptAborted{}
	}
	return string(model.value), nil
}
