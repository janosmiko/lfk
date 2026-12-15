package app

import (
	tea "charm.land/bubbletea/v2"

	"github.com/janosmiko/lfk/internal/model"
	"github.com/janosmiko/lfk/internal/ui"
)

const (
	paneResizeStep     = 2
	paneResizeMaxCount = 7 // digits kept in the count buffer
)

var paneResizeHints = []ui.HintEntry{
	{Key: "h/l", Desc: "sidebar"},
	{Key: "H/L", Desc: "preview"},
	{Key: "=", Desc: "reset"},
	{Key: "esc", Desc: "done"},
}

func (s paneResizeState) pair(level model.Level) [2]int {
	a := s.at(level)
	return [2]int{a.leftPermille, a.rightPermille}
}

// withPair stores p for level without writing through the shared levels map.
func (s paneResizeState) withPair(level model.Level, p [2]int) paneResizeState {
	if s.perLevel {
		s.levels = s.withLevel(level, p[0], p[1])
		return s
	}
	s.leftPermille, s.rightPermille = p[0], p[1]
	return s
}

// handlePaneResizeEntry starts the keyboard resize mode. Callers reach it
// only when no overlay or text input owns the keyboard.
func (m Model) handlePaneResizeEntry(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	key := ui.ActiveKeybindings.PaneResizeMode
	if key == "" || msg.String() != key || m.mode != modeExplorer {
		return m, nil, false
	}
	if m.fullscreenMiddle || m.fullscreenDashboard {
		m.setStatusMessage("Pane resize is unavailable in fullscreen", true)
		return m, scheduleStatusClear(), true
	}
	// A held drag owns the widths, and its release would drop keyboard moves.
	if m.paneResize.drag != dividerNone {
		return m, nil, true
	}
	m.paneResize.mode = true
	m.paneResize.count = ""
	m.paneResize.modeMoved = [2]bool{}
	m.paneResize.modeReset = false
	m.paneResize.modeLevel = m.nav.Level
	m.paneResize.modeStart = m.paneResize.pair(m.nav.Level)
	return m, nil, true
}

func (m Model) handlePaneResizeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
		if (key != "0" || m.paneResize.count != "") && len(m.paneResize.count) < paneResizeMaxCount {
			m.paneResize.count += key
		}
		return m, nil
	}
	exit := key == "esc" || key == "enter" || key == "q" || key == "ctrl+c" || key == ui.ActiveKeybindings.PaneResizeMode
	switch {
	case m.nav.Level != m.paneResize.modeLevel:
		exit = true
	case key == "=": // before the exit keys, so an entry key bound to "=" cannot hide it
		m.paneResize.count = ""
		m.paneResize.modeMoved = [2]bool{true, true}
		m.paneResize.modeReset = true
		m.paneResize = m.paneResize.withPair(m.nav.Level, [2]int{})
		return m.recomposeThemedContent(), nil
	}
	if exit {
		mdl, cmd := m.exitPaneResizeMode()
		return mdl, cmd
	}
	switch key {
	case "h", "left":
		return m.movePaneDivider(dividerLeft, -1), nil
	case "l", "right":
		return m.movePaneDivider(dividerLeft, 1), nil
	case "H", "shift+left":
		return m.movePaneDivider(dividerRight, -1), nil
	case "L", "shift+right":
		return m.movePaneDivider(dividerRight, 1), nil
	}
	m.paneResize.count = ""
	return m, nil
}

// movePaneDivider moves divider d by dir steps. The other pane stays pinned.
func (m Model) movePaneDivider(d paneDivider, dir int) Model {
	n := consumeCountPrefix(&m.paneResize.count) * paneResizeStep * dir
	leftW, _, rightW := m.explorerColumnWidths()
	usable := m.width - 6
	p := m.paneResize.pair(m.nav.Level)

	switch d {
	case dividerLeft:
		if leftW == 0 {
			return m
		}
		w := max(min(max(leftW+n, minPaneWidth), usable-rightW-minPaneWidth), minPaneWidth)
		p = [2]int{widthToPermille(w, usable), widthToPermille(rightW, usable)}
		m.paneResize.modeMoved[0] = true
	case dividerRight:
		w := max(min(max(rightW-n, minPaneWidth), usable-leftW-minPaneWidth), minPaneWidth)
		p[1] = widthToPermille(w, usable)
		if leftW > 0 {
			p[0] = widthToPermille(leftW, usable)
		}
		m.paneResize.modeMoved[1] = true
	}
	m.paneResize = m.paneResize.withPair(m.nav.Level, p)
	return m.recomposeThemedContent()
}

// exitPaneResizeMode leaves the mode and saves the split once, if it changed.
func (m Model) exitPaneResizeMode() (Model, tea.Cmd) {
	s := m.paneResize
	level := s.modeLevel
	p := s.pair(level)
	for i, moved := range s.modeMoved {
		if !moved {
			p[i] = s.modeStart[i]
		}
	}
	// Equal columns at this width can differ at another, so a reset that ends on
	// the default columns saves the default instead of keeping the old pin.
	if (p != s.modeStart || s.modeReset) && level == m.nav.Level {
		cols := m.columnsFor(level, p)
		switch {
		case s.modeReset && cols == m.columnsFor(level, [2]int{}):
			p = [2]int{}
		case cols == m.columnsFor(level, s.modeStart):
			p = s.modeStart
		}
	}
	changed := p != s.modeStart
	s.mode, s.count, s.modeMoved, s.modeStart, s.modeReset = false, "", [2]bool{}, [2]int{}, false
	m.paneResize = s.withPair(level, p)
	m = m.recomposeThemedContent()
	if !changed {
		return m, nil
	}
	save := func() error { return persistPanePrefs(p[0], p[1]) }
	if s.perLevel {
		save = func() error { return persistPaneWidthsPrefs(level, p[0], p[1]) }
	}
	return m, m.reportPrefSaveErr(save())
}

// columnsFor returns the sidebar and preview widths that pair p draws at the
// current terminal width.
func (m Model) columnsFor(level model.Level, p [2]int) [2]int {
	m.paneResize = m.paneResize.withPair(level, p)
	l, _, r := m.explorerColumnWidths()
	return [2]int{l, r}
}
