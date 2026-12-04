package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

type deviceRow struct {
	name    string
	url     string
	pending bool
	locked  *publishedService
	outcome probeOutcome
}

type (
	deviceProbedMsg struct {
		name    string
		url     string
		outcome probeOutcome
	}
	deviceFoundMsg    publishedService
	browseFinishedMsg struct{ err error }
)

type deviceListing struct {
	ctx        context.Context
	events     chan tea.Msg
	stored     map[string]string
	rows       map[string]*deviceRow
	showsAll   bool
	browsing   bool
	remembered bool
	err        error
}

func newDeviceListing(ctx context.Context, stored map[string]string, showsAll bool) *deviceListing {
	listing := &deviceListing{
		ctx:      ctx,
		events:   make(chan tea.Msg),
		stored:   stored,
		rows:     make(map[string]*deviceRow),
		showsAll: showsAll,
		browsing: true,
	}
	for name := range stored {
		listing.probe(name)
	}
	go func() {
		_, err := browseSwipt(ctx, browseLimit, func(found []publishedService) bool {
			listing.send(deviceFoundMsg(found[len(found)-1]))
			return false
		})
		listing.send(browseFinishedMsg{err: err})
	}()
	return listing
}

func (l *deviceListing) send(msg tea.Msg) {
	select {
	case l.events <- msg:
	case <-l.ctx.Done():
	}
}

func (l *deviceListing) next() tea.Msg {
	select {
	case msg := <-l.events:
		return msg
	case <-l.ctx.Done():
		return browseFinishedMsg{err: l.ctx.Err()}
	}
}

func (l *deviceListing) probe(name string) {
	rawURL := l.stored[name]
	l.rows[name] = &deviceRow{name: name, url: rawURL, pending: true}
	go func() {
		probeCtx, cancel := context.WithTimeout(l.ctx, browseLimit)
		defer cancel()
		l.send(deviceProbedMsg{name: name, url: rawURL, outcome: probeDeviceEndpoint(probeCtx, rawURL)})
	}()
}

func (l *deviceListing) handle(msg tea.Msg) {
	switch msg := msg.(type) {
	case deviceProbedMsg:
		if row := l.rows[msg.name]; row != nil && row.url == msg.url {
			row.pending = false
			row.outcome = msg.outcome
		}
	case deviceFoundMsg:
		found := publishedService(msg)
		if found.authenticates {
			for _, rawURL := range l.stored {
				if endpoint, err := parseEndpointURL(rawURL); err == nil && endpoint.url == found.url {
					return
				}
			}
			l.rows[found.url] = &deviceRow{
				name:    found.name,
				url:     found.url,
				locked:  &found,
				outcome: probeOutcome{cells: []string{t("connection.requiresToken")}, reachable: true},
			}
			return
		}
		if rememberDiscovered(l.stored, []publishedService{found}) {
			l.remembered = true
		}
		name, _ := findStoredName(l.stored, found.name)
		if row := l.rows[name]; row == nil || row.url != l.stored[name] {
			l.probe(name)
		}
	case browseFinishedMsg:
		l.browsing = false
		l.err = msg.err
	}
}

func (l *deviceListing) finished() bool {
	if l.err != nil || l.ctx.Err() != nil {
		return true
	}
	if l.browsing {
		return false
	}
	for _, row := range l.rows {
		if row.pending {
			return false
		}
	}
	return true
}

func (l *deviceListing) visible() []*deviceRow {
	var rows []*deviceRow
	for _, row := range l.rows {
		if l.showsAll || row.outcome.reachable {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a *deviceRow, b *deviceRow) int {
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	return rows
}

func (l *deviceListing) table() string {
	var cells [][]string
	for _, row := range l.visible() {
		address := row.url
		if endpoint, err := parseEndpointURL(row.url); err == nil {
			address = endpoint.url
		}
		cells = append(cells, append([]string{row.name, address}, row.outcome.cells...))
	}
	return columns(cells)
}

type deviceListModel struct {
	listing *deviceListing
	spinner spinner.Model
}

func (m deviceListModel) Init() tea.Cmd {
	return tea.Batch(m.listing.next, m.spinner.Tick)
}

func (m deviceListModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if tick, isTick := msg.(spinner.TickMsg); isTick {
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(tick)
		return m, cmd
	}
	m.listing.handle(msg)
	if m.listing.finished() {
		return m, tea.Quit
	}
	return m, m.listing.next
}

func (m deviceListModel) View() tea.View {
	if m.listing.finished() {
		return tea.NewView("")
	}
	table := m.listing.table()
	if table != "" {
		table += "\n"
	}
	return tea.NewView(table + m.spinner.View() + " " + promptFaintStyle.Render(t("driver.lookingForDevices")))
}

func listDevicesCommand(ctx context.Context, showsAll bool) error {
	stored, err := loadStoredDevices()
	if err != nil {
		return err
	}
	known := len(stored)
	listing := newDeviceListing(ctx, stored, showsAll)
	if isTTY(os.Stdout) {
		model := deviceListModel{
			listing: listing,
			spinner: spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(promptActiveStyle)),
		}
		_, _ = tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(os.Stdout), tea.WithoutSignalHandler()).Run()
	} else {
		for !listing.finished() {
			listing.handle(listing.next())
		}
	}
	if listing.err != nil {
		return listing.err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if listing.remembered {
		if err = saveStoredDevices(stored); err != nil {
			return err
		}
	}
	rows := listing.visible()
	switch {
	case len(rows) > 0:
		fmt.Println(listing.table())
	case known == 0 && len(listing.rows) == 0:
		fmt.Fprintln(os.Stderr, t("connection.noneOnNetwork"))
	default:
		fmt.Fprintln(os.Stderr, t("connection.noneOnline"))
	}
	for _, row := range rows {
		if row.locked != nil {
			fmt.Fprintln(os.Stderr, requiresTokenHint(*row.locked))
		}
	}
	return nil
}
