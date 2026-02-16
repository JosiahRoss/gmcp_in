package tui

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JosiahRoss/aardwolf-go-client/internal/aardwolf"
	"github.com/JosiahRoss/aardwolf-go-client/internal/gmcp"
	"github.com/JosiahRoss/aardwolf-go-client/internal/store"
	"github.com/JosiahRoss/aardwolf-go-client/internal/telnet"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type ModelConfig struct {
	Addr  string
	Store *store.Store

	// If true, the model will connect to Addr during Init().
	AutoConnect bool

	// Optional: append incoming output lines to this writer (e.g. con.log).
	ConLog io.Writer
}

type Model struct {
	cfg ModelConfig

	progMu sync.Mutex
	prog   *tea.Program

	connected  bool
	addr       string
	errText    string
	secretNext bool
	lastSecret string
	lastLine   string
	lastLineAt time.Time

	// Viewports
	vp      viewport.Model // main chat scrollback
	vpRoom  viewport.Model // room panel scrollback
	vpNotes viewport.Model // notes panel scrollback
	vpSide  viewport.Model // PANELS tab body scrollback

	in      textinput.Model
	lines   []string
	content string

	// Channel-filtered logs for chat tabs (best-effort classification).
	chatTabs       []string
	chatTab        int
	chanLines      map[string][]string
	chanContent    map[string]string
	chanLastLine   map[string]string
	chanLastLineAt map[string]time.Time

	// Right-side panels.
	sideTabs []string
	sideTab  int
	eqLines  []string
	invLines []string
	scoreLines []string

	hist      []string
	histIndex int

	width  int
	height int

	styles styles

	// Cached layout measurements for mouse-wheel gating.
	mainW      int
	rightW     int
	miniW      int
	gutterW    int
	mainOuterW int
	bodyH      int
	roomBoxH   int
	logBoxH    int
	footerH    int
	rightFooterH int
	logX0      int // scrollable log area start x
	logY0      int // scrollable log area start y
	logY1      int // bottom y (exclusive) of scrollable log area

	roomX0 int
	roomY0 int
	roomY1 int

	mapX0   int
	mapY0   int
	mapY1   int
	notesX0 int
	notesY0 int
	notesY1 int
	sideX0  int
	sideY0  int
	sideY1  int

	// Net
	connMu sync.Mutex
	conn   net.Conn
	writeC chan []byte

	// State (best effort from GMCP)
	roomName    string
	roomZone    string
	roomDesc    string
	roomDetails string
	roomExits   string

	notes string
	// Latest raw map block lines (<MAPSTART> ... <MAPEND>), ANSI preserved.
	mapLines []string

	level  int
	tnl    int
	align  int
	hunger int
	thirst int
	state  string
	pos    string
	enemy  string

	hpCur int
	hpMax int
	mnCur int
	mnMax int
	mvCur int
	mvMax int

	gold int
	bank int
	qp   int

	str   int
	intel int
	wis   int
	dex   int
	con   int
	luck  int
	hr    int
	dr    int

	gmcpEnabled   bool
	gmcpHelloSent bool

	inGame bool

	lastStatsTag string
	// (map rendering intentionally removed; keep no map state here)

	conLogMu sync.Mutex
}

type styles struct {
	// Header
	hBar     lipgloss.Style
	hTitle   lipgloss.Style
	hRight   lipgloss.Style
	hMuted   lipgloss.Style
	hOnline  lipgloss.Style
	hOffline lipgloss.Style

	// Panels
	panel        lipgloss.Style
	panelSoft    lipgloss.Style
	panelTitle   lipgloss.Style
	panelDivider lipgloss.Style
	tab          lipgloss.Style
	tabActive    lipgloss.Style

	// Sidebar
	secTitle lipgloss.Style
	key      lipgloss.Style
	val      lipgloss.Style

	// Footer
	inputBox lipgloss.Style
	miniBox  lipgloss.Style
	prompt   lipgloss.Style
	input    lipgloss.Style
	errLine  lipgloss.Style
	hintLine lipgloss.Style

	// Indicators
	barBack   lipgloss.Style
	barHP     lipgloss.Style
	barHPGood lipgloss.Style
	barHPWarn lipgloss.Style
	barHPBad  lipgloss.Style
	barMana   lipgloss.Style
	barMoves  lipgloss.Style
}

var reEquipSlot = regexp.MustCompile(`(?i)^\[\s*([^\]]+?)\s*\]\s*:\s*`)
var reMapRow = regexp.MustCompile(`^\s*[0-9]+\s*-\s+`)
var reMapTopAxis = regexp.MustCompile(`^\s*[0-9](?:\s+[0-9]){3,}\s*$`)
var reTickVitals = regexp.MustCompile(`^<?\d+/\d+[hm]\s+\d+/\d+[hm]\s+\d+/\d+v\b`)

func NewModel(cfg ModelConfig) *Model {
	vp := viewport.New(0, 0)
	vp.MouseWheelEnabled = true
	vpRoom := viewport.New(0, 0)
	vpRoom.MouseWheelEnabled = true
	vpNotes := viewport.New(0, 0)
	vpNotes.MouseWheelEnabled = true
	vpSide := viewport.New(0, 0)
	vpSide.MouseWheelEnabled = true
	in := textinput.New()
	// We'll render our own prompt so we can style and center the whole input line.
	in.Prompt = ""
	in.CharLimit = 5000
	in.Focus()

	m := &Model{
		cfg:     cfg,
		addr:    cfg.Addr,
		vp:      vp,
		vpRoom:  vpRoom,
		vpNotes: vpNotes,
		vpSide:  vpSide,
		in:      in,
		lines:   make([]string, 0, 4096),
		content: "",
		hist:    make([]string, 0, 512),
		// histIndex is always maintained as len(hist) when not browsing history.
		histIndex: 0,
		writeC:    make(chan []byte, 128),
		mapLines:  make([]string, 0, 64),
	}

	// Chat tabs (matches requested header):
	// [All][Tells/Whispers/][Clan][Newbie][Battle][Other]
	m.chatTabs = []string{"All", "Raw", "Tells/Whispers/", "Clan", "Newbie", "Battle", "Other"}
	m.chatTab = 0
	m.chanLines = make(map[string][]string, len(m.chatTabs))
	m.chanContent = make(map[string]string, len(m.chatTabs))
	m.chanLastLine = make(map[string]string, len(m.chatTabs))
	m.chanLastLineAt = make(map[string]time.Time, len(m.chatTabs))

	// Initialize channel buffers.
	for _, t := range m.chatTabs {
		if t == "All" {
			continue
		}
		m.chanLines[t] = make([]string, 0, 1024)
		m.chanContent[t] = ""
	}

	// Keep these short so they fit in narrow terminals.
	m.sideTabs = []string{"Char", "EQ", "Inv", "Qst", "Notes", "GMCP"}
	m.sideTab = 0

	// If we don't receive an initial WindowSizeMsg (non-TTY or unusual env),
	// render with a sane default instead of appearing blank.
	m.width = 120
	m.height = 40
	m.initStyles()
	m.applyInputStyles()
	m.layout()

	m.hydrateFromStore()

	return m
}

func (m *Model) AttachProgram(p *tea.Program) {
	m.progMu.Lock()
	defer m.progMu.Unlock()
	m.prog = p
}

func (m *Model) Init() tea.Cmd {
	if m.cfg.AutoConnect && strings.TrimSpace(m.addr) != "" {
		// Defer the connect until the program is actually running. Calling
		// Program.Send before Run can deadlock.
		return func() tea.Msg { return ConnectMsg{Addr: m.addr, Timeout: 10 * time.Second} }
	}
	return nil
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case ConnectMsg:
		m.errText = ""
		return m, m.connectCmd(msg)
	case ConnectedMsg:
		m.connected = true
		m.addr = msg.Addr
		m.errText = ""
		m.appendLocal(fmt.Sprintf("[connected] %s", msg.Addr))
		return m, nil
	case DisconnectedMsg:
		m.connected = false
		m.connMu.Lock()
		m.conn = nil
		m.connMu.Unlock()
		m.appendLocal("[disconnected]")
		if msg.Err != nil {
			m.errText = msg.Err.Error()
			m.appendLocal("[error] " + msg.Err.Error())
		}
		return m, nil
	case LineMsg:
		m.appendMudLine(msg.Line)
		return m, nil
	case GMCPMsg:
		m.onGMCP(msg)
		return m, nil
	case TagMsg:
		m.onTag(msg)
		return m, nil
	case TagBlockMsg:
		m.onTagBlock(msg)
		return m, nil
	case GMCPEnabledMsg:
		if m.gmcpEnabled {
			return m, nil
		}
		m.gmcpEnabled = true
		m.appendLocal("[gmcp] enabled")
		if m.sendGMCPHelloAndSupports() {
			m.appendLocal("[gmcp] handshake sent")
		}
		return m, nil
	case ErrMsg:
		m.appendLocal("[error] " + msg.Err.Error())
		m.errText = msg.Err.Error()
		return m, nil
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.initStyles()
		m.applyInputStyles()
		m.layout()
		m.sendNAWS()
		return m, nil
	case tea.MouseMsg:
		// Only allow mouse wheel to scroll viewports inside the app.
		// Otherwise the terminal's native scrollback will move (in no-alt mode)
		// and it feels like you're scrolling "the whole app".
		if m.mouseInMain(msg) {
			var cmd tea.Cmd
			m.vp, cmd = m.vp.Update(msg)
			return m, cmd
		}
		// ROOM panel
		if mouseInRect(msg, 0, m.roomY0-2, m.mainOuterW, m.roomY1+1) {
			var cmd tea.Cmd
			m.vpRoom, cmd = m.vpRoom.Update(msg)
			return m, cmd
		}
		// Right column panels
		if m.rightW > 0 {
			rightX0 := m.mainOuterW + m.gutterW
			rightX1 := rightX0 + (m.rightW + 2)
			headerH := 1
			topH, panelsOuterH := m.rightLayout()
			topY0 := headerH
			topY1 := headerH + topH
			panY0 := topY1 + panelDropRows
			panY1 := panY0 + panelsOuterH

			// MAP top row: not scrollable; ignore mouse wheel here.
			if mouseInRect(msg, rightX0, topY0, rightX1, topY1) {
				return m, nil
			}
			// PANELS
			if mouseInRect(msg, rightX0, panY0, rightX1, panY1) {
				var cmd tea.Cmd
				m.vpSide, cmd = m.vpSide.Update(msg)
				return m, cmd
			}
		}
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			m.closeConn()
			return m, tea.Quit
		case "ctrl+r":
			m.appendLocal("[reconnect]")
			return m, m.connectCmd(ConnectMsg{Addr: m.addr, Timeout: 10 * time.Second})
		case "tab":
			m.setChatTab((m.chatTab + 1) % len(m.chatTabs))
			return m, nil
		case "shift+tab":
			m.setChatTab((m.chatTab - 1 + len(m.chatTabs)) % len(m.chatTabs))
			return m, nil
		case "f9":
			m.setSideTab((m.sideTab - 1 + len(m.sideTabs)) % len(m.sideTabs))
			return m, nil
		case "f10":
			m.setSideTab((m.sideTab + 1) % len(m.sideTabs))
			return m, nil
		case "ctrl+left":
			m.setSideTab((m.sideTab - 1 + len(m.sideTabs)) % len(m.sideTabs))
			return m, nil
		case "ctrl+right":
			m.setSideTab((m.sideTab + 1) % len(m.sideTabs))
			return m, nil
		case "f1":
			m.setChatTab(0)
			return m, nil
		case "f2":
			m.setChatTab(1)
			return m, nil
		case "f3":
			m.setChatTab(2)
			return m, nil
		case "f4":
			m.setChatTab(3)
			return m, nil
		case "f5":
			m.setChatTab(4)
			return m, nil
		case "f6":
			m.setChatTab(5)
			return m, nil
		case "f7":
			m.setChatTab(6)
			return m, nil
		case "f8":
			m.setChatTab(7)
			return m, nil
		case "pgup", "pgdown", "home", "end":
			var cmd tea.Cmd
			m.vp, cmd = m.vp.Update(msg)
			return m, cmd
		case "enter":
			s := strings.TrimSpace(m.in.Value())
			m.in.SetValue("")
			if s == "" {
				return m, nil
			}
			if m.secretNext {
				m.secretNext = false
				// Don't echo, store, or history-record secrets.
				m.lastSecret = s
				m.enqueue([]byte(s + "\r\n"))
				return m, nil
			}
			m.hist = append(m.hist, s)
			if len(m.hist) > 2000 {
				m.hist = m.hist[len(m.hist)-2000:]
			}
			m.histIndex = len(m.hist)
			if strings.HasPrefix(s, "/") {
				return m, m.handleSlash(s)
			}
			m.sendLine(s)
			return m, nil
		case "up":
			if len(m.hist) == 0 {
				return m, nil
			}
			if m.histIndex > 0 {
				m.histIndex--
			} else {
				m.histIndex = 0
			}
			m.in.SetValue(m.hist[m.histIndex])
			m.in.CursorEnd()
			return m, nil
		case "down":
			if len(m.hist) == 0 {
				return m, nil
			}
			if m.histIndex < len(m.hist) {
				m.histIndex++
			}
			if m.histIndex >= len(m.hist) {
				m.histIndex = len(m.hist)
				m.in.SetValue("")
				return m, nil
			}
			m.in.SetValue(m.hist[m.histIndex])
			m.in.CursorEnd()
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return m, cmd
}

func (m *Model) View() string {
	main := m.renderMain()
	// Bottom status line (was previously the header).
	bottom := m.renderHeader()

	return main + "\n" + bottom
}

func (m *Model) initStyles() {
	// Dark-theme palette. Avoid hard background fills (some terminals map dark
	// hex colors poorly), but lean into crisp borders + foreground hierarchy.
	// Keep styles centralized so we don't allocate a ton of lipgloss objects per frame.
	fg := lipgloss.Color("#e6edf3")
	muted := lipgloss.Color("#9aa7b8")
	accent := lipgloss.Color("#00d7ff")  // cyan
	accent2 := lipgloss.Color("#f97316") // orange
	good := lipgloss.Color("#34d399")
	bad := lipgloss.Color("#fb7185")
	border := lipgloss.Color("#334155")
	borderSoft := lipgloss.Color("#243244")
	divider := lipgloss.Color("#2a3b4f")

	m.styles.hBar = lipgloss.NewStyle().Foreground(fg).Padding(0, 1)
	m.styles.hTitle = lipgloss.NewStyle().Foreground(accent).Bold(true)
	m.styles.hRight = lipgloss.NewStyle().Foreground(muted)
	m.styles.hMuted = lipgloss.NewStyle().Foreground(muted)
	m.styles.hOnline = lipgloss.NewStyle().Foreground(good).Bold(true)
	m.styles.hOffline = lipgloss.NewStyle().Foreground(bad).Bold(true)

	m.styles.panel = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Padding(0, 1)
	m.styles.panelSoft = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderSoft).
		Padding(0, 1)
	m.styles.panelTitle = lipgloss.NewStyle().Foreground(accent2).Bold(true)
	m.styles.panelDivider = lipgloss.NewStyle().Foreground(divider)
	m.styles.tab = lipgloss.NewStyle().Foreground(muted)
	m.styles.tabActive = lipgloss.NewStyle().Foreground(fg).Bold(true).Underline(true).Padding(0, 1)

	m.styles.secTitle = lipgloss.NewStyle().Foreground(accent).Bold(true)
	m.styles.key = lipgloss.NewStyle().Foreground(muted)
	m.styles.val = lipgloss.NewStyle().Foreground(fg)

	m.styles.inputBox = lipgloss.NewStyle().
		Foreground(fg).
		Padding(0, 1).
		// Keep the input to a single terminal line: draw only left/right borders.
		Border(lipgloss.RoundedBorder(), false, true, false, true).
		BorderForeground(borderSoft)
	m.styles.miniBox = lipgloss.NewStyle().
		Foreground(fg).
		Padding(0, 1).
		// Single-line "mini panel" to the right of input.
		Border(lipgloss.RoundedBorder(), false, true, false, true).
		BorderForeground(borderSoft)
	m.styles.prompt = lipgloss.NewStyle().Foreground(accent2).Bold(true)
	m.styles.input = lipgloss.NewStyle().Foreground(fg)
	m.styles.errLine = lipgloss.NewStyle().Foreground(bad)
	m.styles.hintLine = lipgloss.NewStyle().Foreground(muted)

	// Truecolor, Unicode-friendly meters.
	m.styles.barBack = lipgloss.NewStyle().Foreground(lipgloss.Color("#2b3a4c"))
	// Fixed meter colors (user preference).
	m.styles.barHP = lipgloss.NewStyle().Foreground(lipgloss.Color("#ef4444"))   // red
	m.styles.barMana = lipgloss.NewStyle().Foreground(lipgloss.Color("#3b82f6")) // blue
	m.styles.barMoves = lipgloss.NewStyle().Foreground(lipgloss.Color("#22c55e")) // green

	// Legacy fields kept for now (some codepaths still call meter()).
	m.styles.barHPGood = lipgloss.NewStyle().Foreground(good)                      // green
	m.styles.barHPWarn = lipgloss.NewStyle().Foreground(lipgloss.Color("#fbbf24")) // amber
	m.styles.barHPBad = lipgloss.NewStyle().Foreground(bad)                        // rose
}

func (m *Model) applyInputStyles() {
	// Keep the input readable and cursor obvious on our dark-ish background.
	m.in.TextStyle = m.styles.input
	m.in.Cursor.Style = lipgloss.NewStyle().Reverse(true)
}

func (m *Model) layout() {
	// Layout:
	// - bottom status line: 1 line
	// - body: fills remaining (input is in ROOM header)
	// - footer: only used on narrow terminals (classic mode)
	const bottomH = 1

	// No global footer now; vitals are rendered compactly in the bottom status line.
	m.footerH = 0
	// No right footer: keep the area under PANELS free (user preference).
	m.rightFooterH = 0
	bodyH := m.height - bottomH
	if bodyH < 10 {
		bodyH = 10
	}

	// Main window: keep to roughly splash-screen width (80) plus chrome when possible,
	// but on wide terminals push the center divider to the right to give the left
	// column (CHATS/ROOM) more room.
	// Lipgloss Style.Width does NOT include borders, so budget 2 cols per boxed
	// column for left+right borders (4 total), plus an optional gutter.
	mainW := 82 // style width (content+padding), not counting border columns
	// Leave a 1-col gutter to avoid terminal autowrap artifacts when rendering
	// exactly to the last column.
	gutter := 1
	if m.width < 70 {
		gutter = 0
	}
	availW := m.width - gutter - 4
	if availW < 40 {
		availW = m.width - 4
		gutter = 0
	}
	// Right column: only show it when we have enough width. When it is shown,
	// keep the left column at a fixed, readable width.
	//
	// User request: left window width should match:
	//   [  -----------------------------------------------------------------------------  ]
	// which is 83 columns including the brackets.
	const targetLeftOuterW = 83
	const targetLeftStyleW = targetLeftOuterW - 2 // style width excludes border columns
	const minRightW = 44
	rightW := 0
	if availW >= targetLeftStyleW+minRightW {
		mainW = targetLeftStyleW
		rightW = availW - mainW
	} else {
		// If we can't fit the right side, collapse it entirely.
		rightW = 0
		mainW = max(40, availW)
	}
	if rightW > 0 {
		// Wide terminal mode: no footer.
		m.footerH = 0
		m.rightFooterH = 0
		bodyH = m.height - bottomH
	} else {
		// Narrow terminal mode: no footer.
		m.footerH = 0
		m.rightFooterH = 0
		bodyH = m.height - bottomH
	}
	if bodyH < 10 {
		bodyH = 10
	}

	// Split body into chat (top-left) and room (above input).
	// Target proportions roughly match the UI mock:
	// - CHATS: ~55% of body height
	// - ROOM: remaining, but grow if description needs it (within limits)
	const sep = 1 // JoinVertical adds one separator newline between chat and room
	minChatOuter := 8
	if bodyH < 16 {
		minChatOuter = 6
	}

	// Start from a proportional split.
	targetChatOuter := int(float64(bodyH) * 0.55)
	if targetChatOuter < minChatOuter {
		targetChatOuter = minChatOuter
	}

	maxRoomOuter := bodyH - minChatOuter - sep
	if maxRoomOuter < 6 {
		maxRoomOuter = 6
	}

	// Estimate how many lines the ROOM panel needs to show the full description.
	// Use the same width as renderRoomPanel().
	roomW := max(0, mainW-2)
	requiredDescLines := wrapLinesCount(m.roomDescFull(), roomW)
	requiredRoomInner := 3 + requiredDescLines + 2 // title+divider+name + desc + chars+objs
	if strings.TrimSpace(m.roomDetails) != "" {
		requiredRoomInner++ // details line
	}
	requiredRoomOuter := requiredRoomInner + 2 // add border rows

	// Clamp the room so it doesn't eat the entire screen; keep chat usable.
	roomSoftMax := bodyH - max(minChatOuter, targetChatOuter) - sep
	if roomSoftMax < 6 {
		roomSoftMax = 6
	}
	roomBoxH := min(requiredRoomOuter, min(maxRoomOuter, roomSoftMax))
	if roomBoxH < 6 {
		roomBoxH = 6
	}

	// If there is plenty of space, keep the split close to the mock proportions.
	// Otherwise, let the room take what it needs and give the rest to chat.
	logBoxH := bodyH - roomBoxH - sep
	if logBoxH > targetChatOuter {
		// Grow ROOM back up (toward the remaining height), but keep a floor.
		extra := logBoxH - targetChatOuter
		canGive := min(extra, max(0, maxRoomOuter-roomBoxH))
		roomBoxH += canGive
		logBoxH = bodyH - roomBoxH - sep
	}
	if logBoxH < minChatOuter {
		logBoxH = minChatOuter
		roomBoxH = max(6, bodyH-logBoxH-sep)
	}

	// Log panel contains: tabs/title (1) + divider (1) + main area + exits (1).
	// We intentionally do NOT render a minimap gutter inside CHATS (per mock).
	miniW := 0
	// Chat panel has: title (1) + divider (1) + main area + exits line (1).
	mainAreaH := max(3, (logBoxH-2)-3)
	m.vp.Height = mainAreaH
	m.vp.Width = max(20, (mainW-2)-miniW-1)

	m.mainW = mainW
	m.rightW = rightW
	m.miniW = miniW
	m.bodyH = bodyH
	m.roomBoxH = roomBoxH
	m.logBoxH = logBoxH
	m.gutterW = gutter
	m.mainOuterW = mainW + 2 // add border columns

	// Mouse gating: only allow wheel scrolling inside the main log area.
	m.logX0 = 0
	m.logY0 = 0
	m.logY1 = logBoxH

	// Room scroll region (interior, excluding borders and title+divider).
	m.roomX0 = 1
	m.roomY0 = logBoxH + 1 + 2 // border + title+divider
	m.roomY1 = logBoxH + roomBoxH - 1 // exclude bottom border

	// Keep the text input at a predictable size.
	// User constraint: max command approx "take something from somthing" + 5 spaces.
	const inputTarget = 33
	m.in.Width = inputTarget
}

func (m *Model) mouseInMain(msg tea.MouseMsg) bool {
	// Bubble Tea mouse coordinates are 0-based.
	// Only scroll when the mouse is in the main (log) panel.
	if msg.X < m.logX0 || msg.X >= m.logX0+m.mainOuterW {
		return false
	}
	if msg.Y < m.logY0 || msg.Y >= m.logY1 {
		return false
	}
	switch msg.Type {
	case tea.MouseWheelUp, tea.MouseWheelDown, tea.MouseWheelLeft, tea.MouseWheelRight:
		return true
	default:
		return false
	}
}

func mouseInRect(msg tea.MouseMsg, x0, y0, x1, y1 int) bool {
	if msg.X < x0 || msg.X >= x1 {
		return false
	}
	if msg.Y < y0 || msg.Y >= y1 {
		return false
	}
	switch msg.Type {
	case tea.MouseWheelUp, tea.MouseWheelDown, tea.MouseWheelLeft, tea.MouseWheelRight:
		return true
	default:
		return false
	}
}

// Fixed-size empty "map" placeholder window above PANELS (no borders).
// These constants must be used consistently by both rightLayout() and
// renderRightColumn(); otherwise the layout will clamp the window size.
const (
	mapPlaceholderW = 30
	mapPlaceholderH = 21
	panelDropRows   = 0
)

func (m *Model) rightLayout() (topH int, panelsOuterH int) {
	// Outer width/height budgeting for the right column.
	// The right column is comprised of:
	// - top row: fixed-size window (no content)
	// - panels: PANELS (boxed)
	// - bottom bar: vitals + input + stats (unboxed)
	// JoinVertical newlines don't add blank rows; only explicit spacer rows do.
	const sep = panelDropRows

	// Account for the separator newline between PANELS and the bottom bar.
	rightBodyH := m.bodyH
	if m.rightW > 0 {
		// - rightFooterH lines at the bottom (currently 0)
		// - 1 separator newline between MAP and PANELS
		rightBodyH = max(0, m.bodyH-m.rightFooterH)
	}

	// Fixed-size placeholder above PANELS. If the terminal is too short,
	// clamp the placeholder and keep PANELS at a minimum workable height.
	wantTop := mapPlaceholderH

	minPanelsOuter := 6
	// Allow the fixed top window to shrink substantially; it's an empty placeholder.
	maxTop := max(1, rightBodyH-minPanelsOuter-sep)
	topH = min(max(wantTop, 1), maxTop)
	if topH < 1 {
		topH = 1
	}
	panelsOuterH = max(6, rightBodyH-topH-sep)

	return
}

func (m *Model) hydrateFromStore() {
	if m.cfg.Store == nil {
		return
	}

	// Seed scrollback so you have context on reconnect/start.
	if rec, err := m.cfg.Store.RecentLines(200); err == nil && len(rec) > 0 {
		for _, dl := range rec {
			dir, line := dl[0], dl[1]
			switch dir {
			case "out":
				m.lines = append(m.lines, lipgloss.NewStyle().Foreground(lipgloss.Color("#9aa7b8")).Render("> "+line))
			default:
				m.lines = append(m.lines, line)
			}
		}
		m.rebuildContent()
		m.vp.GotoBottom()
	}

	// Hydrate character + room fields.
	if kv, err := m.cfg.Store.GetStateScope("char"); err == nil {
		if s := kv["room.name"]; s != "" {
			m.roomName = s
		}
		if s := kv["room.zone"]; s != "" {
			m.roomZone = s
		}
		if s := kv["room.desc"]; s != "" {
			m.roomDesc = s
		}
		if s := kv["room.details"]; s != "" {
			m.roomDetails = s
		}
		m.level = atoi0(kv["level"])
		m.tnl = atoi0(kv["tnl"])
		m.align = atoi0(kv["align"])
		m.hunger = atoi0(kv["hunger"])
		m.thirst = atoi0(kv["thirst"])
		if s := kv["pos"]; s != "" && s != "-" {
			m.pos = s
		}
		if s := kv["enemy"]; s != "" && s != "-" {
			m.enemy = s
		}
		if s := kv["state"]; s != "" && s != "-" {
			m.state = s
		}
	}

	// Hydrate stats.
	m.str = atoiState(m.cfg.Store, "char", "str", m.str)
	m.intel = atoiState(m.cfg.Store, "char", "int", m.intel)
	m.wis = atoiState(m.cfg.Store, "char", "wis", m.wis)
	m.dex = atoiState(m.cfg.Store, "char", "dex", m.dex)
	m.con = atoiState(m.cfg.Store, "char", "con", m.con)
	m.luck = atoiState(m.cfg.Store, "char", "luck", m.luck)
	m.hr = atoiState(m.cfg.Store, "char", "hr", m.hr)
	m.dr = atoiState(m.cfg.Store, "char", "dr", m.dr)

	// Hydrate vitals.
	m.hpCur = atoiState(m.cfg.Store, "char", "hp", m.hpCur)
	m.hpMax = atoiState(m.cfg.Store, "char", "maxhp", m.hpMax)
	m.mnCur = atoiState(m.cfg.Store, "char", "mana", m.mnCur)
	m.mnMax = atoiState(m.cfg.Store, "char", "maxmana", m.mnMax)
	m.mvCur = atoiState(m.cfg.Store, "char", "moves", m.mvCur)
	m.mvMax = atoiState(m.cfg.Store, "char", "maxmoves", m.mvMax)

	// Hydrate worth.
	m.gold = atoiState(m.cfg.Store, "char", "gold", m.gold)
	m.bank = atoiState(m.cfg.Store, "char", "bank", m.bank)
	m.qp = atoiState(m.cfg.Store, "char", "qp", m.qp)

	m.appendLocal("[rehydrate] loaded last-known state from DB")
}

func atoi0(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func atoiState(st *store.Store, scope, key string, def int) int {
	v, ok, err := st.GetState(scope, key)
	if err != nil || !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func (m *Model) renderHeader() string {
	left := m.styles.hBar.Render(m.styles.hTitle.Render("Aardwolf") + m.styles.hMuted.Render(" | ") + m.styles.hMuted.Render("Go Client"))

	conn := m.styles.hOffline.Render("OFFLINE")
	if m.connected {
		conn = m.styles.hOnline.Render("ONLINE")
	}
	g := "gmcp:off"
	if m.gmcpEnabled {
		g = "gmcp:on"
	}
	where := "-"
	if strings.TrimSpace(m.roomName) != "" {
		where = m.roomName
	}

	rightText := fmt.Sprintf("%s  %s  %s  %s", conn, g, m.addr, where)
	right := m.styles.hBar.Render(m.styles.hRight.Render(rightText))

	w := m.width
	if w <= 0 {
		w = 80
	}

	wLeft := lipgloss.Width(left)
	// Truncate right if it can't fit with the left segment.
	maxRight := max(0, w-wLeft-1)
	right = truncByWidth(right, maxRight)
	wRight := lipgloss.Width(right)

	// Compact vitals live in the bottom status line with the title (per user request).
	midMax := max(0, w-wLeft-wRight-2)
	mid := ""
	if midMax >= 10 {
		mid = m.styles.hMuted.Render(m.renderVitalsCompact(midMax))
	}
	wMid := lipgloss.Width(mid)

	// Assemble: left + " " + mid + padding + right
	sep1 := 1
	pad := w - wLeft - sep1 - wMid - wRight
	if pad < 1 {
		// If we can't fit mid, drop it entirely.
		mid = ""
		wMid = 0
		pad = w - wLeft - sep1 - wMid - wRight
		if pad < 1 {
			// Still too wide; truncate right again.
			right = truncByWidth(right, max(0, w-wLeft-1))
			wRight = lipgloss.Width(right)
			pad = max(1, w-wLeft-sep1-wRight)
		}
	}

	return left + strings.Repeat(" ", sep1) + mid + strings.Repeat(" ", pad) + right
}

func (m *Model) renderMain() string {
	// lipgloss Style.Height does not include borders; subtract 2 so the final
	// boxed panel height matches our outer layout budget.
	chatH := max(1, m.logBoxH-2)
	roomH := max(1, m.roomBoxH-2)
	chat := m.styles.panelSoft.Width(m.mainW).Height(chatH).Render(m.renderChatPanel())
	room := m.styles.panelSoft.Width(m.mainW).Height(roomH).Render(m.renderRoomPanel(roomH))
	left := lipgloss.JoinVertical(lipgloss.Top, chat, room)

	// When the terminal is narrow, we collapse the right column to avoid overflow.
	if m.rightW <= 0 {
		return left
	}

	// Important: renderRightColumn() already returns boxed panels. Wrapping it
	// again causes the content width to exceed the pane width, which triggers
	// terminal line-wrapping and makes the left column appear to "disappear".
	right := m.renderRightColumn()
	gut := ""
	if m.gutterW > 0 {
		gut = strings.Repeat(" ", m.gutterW)
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, left, gut, right)
}

func (m *Model) renderChatTabsFit(maxW int) string {
	if maxW <= 0 {
		return ""
	}
	out := make([]string, 0, len(m.chatTabs))
	cur := 0
	for i, t := range m.chatTabs {
		var seg string
		if i == m.chatTab {
			seg = m.styles.tabActive.Render(t)
		} else {
			seg = m.styles.tab.Render(t)
		}
		token := "[" + seg + "]"
		tw := lipgloss.Width(token)
		if cur+tw > maxW {
			break
		}
		out = append(out, token)
		cur += tw
	}
	return strings.Join(out, "")
}

func (m *Model) renderChatPanel() string {
	w := max(0, m.mainW-2)
	prefix := m.styles.panelTitle.Render("CHATS") + m.styles.panelDivider.Render("  ")
	tabs := m.renderChatTabsFit(max(0, w-lipgloss.Width(prefix)))
	title := prefix + tabs
	divider := m.styles.panelDivider.Render(strings.Repeat("─", w))

	main := m.vp.View()
	exits := m.renderExitsLine(w)
	return title + "\n" + divider + "\n" + main + "\n" + exits
}

func (m *Model) renderRoomPanel(maxLines int) string {
	w := max(0, m.mainW-2)

	desc := m.roomDescFull()
	details := strings.TrimSpace(m.roomDetails)
	chars := strings.TrimSpace(m.roomCharsPreview())
	objs := strings.TrimSpace(m.roomObjsPreview())

	// Input in ROOM header (single line).
	// Keep it readable (no box) and truncate to fit.
	input := m.styles.prompt.Render("> ") + m.in.View()
	input = truncByWidth(input, max(0, w-6))
	titleText := "ROOM"
	if strings.TrimSpace(m.roomName) != "" {
		titleText = m.roomName
	}
	titleLeft := m.styles.panelTitle.Render(truncByWidth(titleText, max(0, w-10)))
	space := w - lipgloss.Width(titleLeft) - lipgloss.Width(input)
	if space < 1 {
		space = 1
	}
	title := titleLeft + strings.Repeat(" ", space) + input
	divider := m.styles.panelDivider.Render(strings.Repeat("─", w))

	// Scrollable body: wrap to width and let the viewport handle height.
	bodyH := max(1, maxLines-2)
	m.vpRoom.Width = w
	m.vpRoom.Height = bodyH

	roomLines := []string{}
	if z := strings.TrimSpace(m.roomZone); z != "" && z != "-" {
		roomLines = append(roomLines, m.styles.hMuted.Render(truncByWidth(z, w)))
	}
	if details != "" {
		roomLines = append(roomLines, m.styles.hMuted.Render(truncByWidth(details, w)))
	}
	// Preserve MUD ANSI colors in room description lines.
	for _, dl := range strings.Split(strings.ReplaceAll(desc, "\r", ""), "\n") {
		if strings.TrimSpace(stripANSI(dl)) == "" {
			roomLines = append(roomLines, "")
			continue
		}
		roomLines = append(roomLines, truncANSIByWidth(dl, w))
	}
	// Room chars/objs: each entry on its own line, unlabeled (per user preference).
	if chars != "" {
		roomLines = append(roomLines, "")
		for _, ln := range strings.Split(chars, "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			roomLines = append(roomLines, truncANSIByWidth(ln, w))
		}
	}
	if objs != "" {
		roomLines = append(roomLines, "")
		for _, ln := range strings.Split(objs, "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			roomLines = append(roomLines, truncANSIByWidth(ln, w))
		}
	}

	m.vpRoom.SetContent(strings.Join(roomLines, "\n"))
	body := m.vpRoom.View()
	return title + "\n" + divider + "\n" + body
}

func (m *Model) roomDescFull() string {
	if strings.TrimSpace(m.roomDesc) != "" {
		return m.roomDesc
	}
	if m.cfg.Store != nil {
		if v, ok, _ := m.cfg.Store.GetState("tagblock", "rdesc"); ok && strings.TrimSpace(v) != "" {
			return v
		}
		if v, ok, _ := m.cfg.Store.GetState("char", "room.desc"); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (m *Model) renderExitsLine(w int) string {
	if w <= 0 {
		return ""
	}
	ex := strings.TrimSpace(m.roomExits)
	if ex == "" && m.cfg.Store != nil {
		if v, ok, _ := m.cfg.Store.GetState("char", "room.exits"); ok && strings.TrimSpace(v) != "" {
			ex = strings.TrimSpace(v)
		}
	}
	if ex == "" {
		ex = "-"
	}
	s := fmt.Sprintf("[ Exits: %s ]", ex)
	return truncByWidth(m.styles.hMuted.Render(s), w)
}

func (m *Model) roomCharsPreview() string {
	if m.cfg.Store == nil {
		return ""
	}
	v, ok, _ := m.cfg.Store.GetState("tagblock", "roomchars")
	if !ok || strings.TrimSpace(v) == "" {
		return ""
	}
	ls := strings.Split(v, "\n")
	out := make([]string, 0, len(ls))
	for _, s := range ls {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func (m *Model) roomObjsPreview() string {
	if m.cfg.Store == nil {
		return ""
	}
	for _, key := range []string{"roomobjs", "roomobj", "roomobjects"} {
		v, ok, _ := m.cfg.Store.GetState("tagblock", key)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		ls := strings.Split(v, "\n")
		out := make([]string, 0, len(ls))
		for _, s := range ls {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
	}
	return ""
}

func (m *Model) roomDescPreview(maxW int) string {
	// Prefer a real room description if present. If the stored value looks like
	// a room flag (e.g. "safe"), prefer tagged {rdesc} content when available.
	if strings.TrimSpace(m.roomDesc) != "" {
		rd := strings.TrimSpace(m.roomDesc)
		looksLikeFlag := !strings.ContainsAny(rd, " \t") && len(rd) <= 20
		if looksLikeFlag && m.cfg.Store != nil {
			if v, ok, _ := m.cfg.Store.GetState("tagblock", "rdesc"); ok && strings.TrimSpace(v) != "" {
				s := strings.TrimSpace(v)
				s = strings.ReplaceAll(s, "\n", " ")
				return truncByWidth(s, maxW)
			}
		}
		s := strings.ReplaceAll(strings.TrimSpace(m.roomDesc), "\r", "")
		s = strings.ReplaceAll(s, "\n", " ")
		return truncByWidth(s, maxW)
	}
	if m.cfg.Store != nil {
		for _, key := range []string{"rdesc", "roomdesc", "room", "desc"} {
			v, ok, _ := m.cfg.Store.GetState("tagblock", key)
			if !ok || strings.TrimSpace(v) == "" {
				continue
			}
			s := strings.TrimSpace(v)
			s = strings.ReplaceAll(s, "\n", " ")
			return truncByWidth(s, maxW)
		}
	}
	return "(no description yet)"
}

func (m *Model) renderRightColumn() string {
	if m.rightW <= 0 {
		return ""
	}

	bodyH := m.bodyH
	if bodyH < 10 {
		bodyH = 10
	}

	topH, panelsOuterH := m.rightLayout()

	// Fixed-size map window centered above PANELS.
	rightOuterW := m.rightW + 2
	mapOuterW := min(rightOuterW, mapPlaceholderW)
	mapOuterH := min(topH, mapPlaceholderH)
	mapInnerW := max(1, mapOuterW-2)
	mapInnerH := max(1, mapOuterH-2)
	leftPad := 0
	rightPad := 0
	if rightOuterW > mapOuterW {
		leftPad = (rightOuterW - mapOuterW) / 2
		rightPad = rightOuterW - mapOuterW - leftPad
	}
	lp := ""
	rp := ""
	if leftPad > 0 {
		lp = strings.Repeat(" ", leftPad)
	}
	if rightPad > 0 {
		rp = strings.Repeat(" ", rightPad)
	}
	// Render latest map block into the fixed-size top window with a border.
	// Important: pad every line to the full right column width so we fully
	// overwrite previous frame content (prevents "ghost margins").
	mapRendered := make([]string, 0, mapOuterH)
	if mapOuterW >= 2 && mapOuterH >= 2 {
		mapRendered = append(mapRendered, "┌"+strings.Repeat("─", mapInnerW)+"┐")
		for i := 0; i < mapInnerH; i++ {
			line := ""
			if i < len(m.mapLines) {
				line = fitANSIToWidth(m.mapLines[i], mapInnerW)
			} else {
				line = strings.Repeat(" ", mapInnerW)
			}
			mapRendered = append(mapRendered, "│"+line+"│")
		}
		mapRendered = append(mapRendered, "└"+strings.Repeat("─", mapInnerW)+"┘")
	} else {
		for i := 0; i < mapOuterH; i++ {
			line := ""
			if i < len(m.mapLines) {
				line = fitANSIToWidth(m.mapLines[i], mapOuterW)
			} else {
				line = strings.Repeat(" ", mapOuterW)
			}
			mapRendered = append(mapRendered, line)
		}
	}
	lines := make([]string, 0, topH)
	for i := 0; i < topH; i++ {
		if i < len(mapRendered) {
			lines = append(lines, lp+mapRendered[i]+rp)
		} else {
			lines = append(lines, strings.Repeat(" ", rightOuterW))
		}
	}
	top := strings.Join(lines, "\n")
	spacerLines := make([]string, 0, panelDropRows)
	for i := 0; i < panelDropRows; i++ {
		spacerLines = append(spacerLines, strings.Repeat(" ", rightOuterW))
	}
	spacer := strings.Join(spacerLines, "\n")

	dataPanel := m.styles.panelSoft.Width(m.rightW).Height(max(1, panelsOuterH-2)).Render(m.renderDataPanel(panelsOuterH))
	footer := strings.TrimRight(m.renderRightFooter(), "\n")
	if strings.TrimSpace(footer) == "" {
		if panelDropRows > 0 {
			return lipgloss.JoinVertical(lipgloss.Top, top, spacer, dataPanel)
		}
		return lipgloss.JoinVertical(lipgloss.Top, top, dataPanel)
	}
	if panelDropRows > 0 {
		return lipgloss.JoinVertical(lipgloss.Top, top, spacer, dataPanel, footer)
	}
	return lipgloss.JoinVertical(lipgloss.Top, top, dataPanel, footer)
}

func fitANSIToWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = truncANSIByWidth(strings.ReplaceAll(s, "\r", ""), w)
	vis := lipgloss.Width(s)
	if vis < w {
		return s + strings.Repeat(" ", w-vis)
	}
	return s
}

func normalizeMapBlockLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.ReplaceAll(raw, "\r", "")
		t := strings.TrimSpace(stripANSI(line))
		if t == "" {
			out = append(out, "")
			continue
		}
		lt := strings.ToLower(t)
		// Stop before exits/extra room text; keep only map body.
		if strings.HasPrefix(lt, "exits:") || strings.HasPrefix(lt, "[ exits:") {
			break
		}
		out = append(out, line)
	}
	return out
}

func normalizeEquipSlotLine(s string) string {
	plain := stripANSI(s)
	m := reEquipSlot.FindStringSubmatch(plain)
	if len(m) != 2 {
		return s
	}
	slot := strings.TrimSpace(strings.ToLower(m[1]))
	transformed := false
	for _, p := range []string{"used as ", "worn on ", "worn around ", "worn as "} {
		if strings.HasPrefix(slot, p) {
			slot = strings.TrimSpace(strings.TrimPrefix(slot, p))
			transformed = true
			break
		}
	}
	switch slot {
	case "primary weapon":
		slot = "weapon"
		transformed = true
	case "secondary weapon":
		slot = "offhand"
		transformed = true
	case "floating nearby":
		slot = "floating"
		transformed = true
	}
	if !transformed {
		return s
	}
	parts := strings.Fields(slot)
	for i := range parts {
		if len(parts[i]) == 0 {
			continue
		}
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	label := strings.Join(parts, " ")
	rest := ""
	if i := strings.Index(s, ":"); i >= 0 {
		rest = strings.TrimSpace(s[i+1:])
	}
	if strings.TrimSpace(rest) == "" {
		return label + ":"
	}
	return label + ": " + rest
}

func (m *Model) renderNotesPanel(h, styleW int) string {
	w := max(0, styleW-2)
	title := m.styles.panelTitle.Render("NOTES")
	divider := m.styles.panelDivider.Render(strings.Repeat("─", w))
	bodyH := max(1, h-4)
	m.vpNotes.Width = w
	m.vpNotes.Height = bodyH

	text := strings.TrimSpace(m.notes)
	if text == "" && m.cfg.Store != nil {
		if v, ok, _ := m.cfg.Store.GetState("notes", "text"); ok {
			text = strings.TrimSpace(v)
		}
	}
	lines := []string{}
	if text != "" {
		lines = wrapLines(text, w, 1000000)
	}
	if len(lines) == 0 {
		lines = []string{m.styles.hMuted.Render("(empty)")}
	} else {
		for i := range lines {
			lines[i] = m.styles.hMuted.Render(truncByWidth(lines[i], w))
		}
	}
	m.vpNotes.SetContent(strings.Join(lines, "\n"))
	body := m.vpNotes.View()
	return title + "\n" + divider + "\n" + body
}

func (m *Model) renderCharacterPanel(h int) string {
	w := max(0, m.rightW-2)
	title := m.styles.panelTitle.Render("CHARACTER")
	divider := m.styles.panelDivider.Render(strings.Repeat("─", w))
	lines := []string{
		title,
		divider,
		fmt.Sprintf("Level %s  Align %s  %s", itoa0(m.level), itoa0(m.align), scrubEmpty(m.pos)),
		fmt.Sprintf("State %s  H/T %s/%s", scrubEmpty(m.state), itoa0(m.hunger), itoa0(m.thirst)),
		"",
		fmt.Sprintf("STR %s", itoa0(m.str)),
		fmt.Sprintf("INT %s", itoa0(m.intel)),
		fmt.Sprintf("WIS %s", itoa0(m.wis)),
		fmt.Sprintf("DEX %s", itoa0(m.dex)),
		fmt.Sprintf("CON %s", itoa0(m.con)),
		fmt.Sprintf("LCK %s", itoa0(m.luck)),
	}
	// Fit to height; lipgloss will pad/truncate but we keep it roughly bounded.
	if len(lines) > max(3, h-2) {
		lines = lines[:max(3, h-2)]
	}
	// Truncate long lines by width.
	for i := range lines {
		lines[i] = truncByWidth(lines[i], w)
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderSideTabsFit(maxW int) string {
	if maxW <= 0 {
		return ""
	}
	out := make([]string, 0, len(m.sideTabs))
	cur := 0
	for i, t := range m.sideTabs {
		var seg string
		if i == m.sideTab {
			seg = m.styles.tabActive.Render(t)
		} else {
			seg = m.styles.tab.Render(t)
		}
		segW := lipgloss.Width(seg)
		sepW := 0
		if len(out) > 0 {
			sepW = 1
		}
		if cur+sepW+segW > maxW {
			break
		}
		if len(out) > 0 {
			cur += 1
		}
		out = append(out, seg)
		cur += segW
	}
	return strings.Join(out, " ")
}

func (m *Model) renderDataPanel(h int) string {
	w := max(0, m.rightW-2)
	prefix := m.styles.panelTitle.Render("PANELS") + m.styles.panelDivider.Render("  ")
	tabs := m.renderSideTabsFit(max(0, w-lipgloss.Width(prefix)))
	title := prefix + tabs
	divider := m.styles.panelDivider.Render(strings.Repeat("─", w))

	bodyH := max(1, h-4)
	m.vpSide.Width = w
	m.vpSide.Height = bodyH
	bodyLines := m.renderSideTabBody(1000000, w) // viewport handles height; keep content complete
	m.vpSide.SetContent(strings.Join(bodyLines, "\n"))
	body := m.vpSide.View()
	return title + "\n" + divider + "\n" + body
}

func (m *Model) renderSideTabBody(maxLines, w int) []string {
	switch m.sideTabs[m.sideTab] {
	case "EQ":
		if len(m.eqLines) == 0 {
			return []string{
				m.styles.hMuted.Render("Empty."),
				m.styles.hMuted.Render("Type: eq"),
			}
		}
		return clipLines(m.eqLines, maxLines, w)
	case "Inv":
		if len(m.invLines) == 0 {
			return []string{
				m.styles.hMuted.Render("Empty."),
				m.styles.hMuted.Render("Type: inv"),
			}
		}
		return clipLines(m.invLines, maxLines, w)
	case "Qst":
		if m.cfg.Store == nil {
			return []string{m.styles.hMuted.Render("(no DB)")}
		}
		v, ok, _ := m.cfg.Store.GetState("quest", "comm.quest")
		if !ok || strings.TrimSpace(v) == "" {
			return []string{
				m.styles.hMuted.Render("(waiting)"),
				m.styles.hMuted.Render("Needs GMCP comm.quest."),
			}
		}
		return clipLines(strings.Split(v, "\n"), maxLines, w)
	case "GMCP":
		if m.cfg.Store == nil {
			return []string{m.styles.hMuted.Render("(no DB)")}
		}
		kv, err := m.cfg.Store.GetStateScope("gmcp")
		if err != nil || len(kv) == 0 {
			return []string{
				m.styles.hMuted.Render("(waiting)"),
				m.styles.hMuted.Render("No GMCP modules cached yet."),
			}
		}
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > maxLines {
			keys = keys[len(keys)-maxLines:]
		}
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			out = append(out, truncByWidth(k, w))
		}
		return out
	case "Notes":
		text := strings.TrimSpace(m.notes)
		if text == "" && m.cfg.Store != nil {
			if v, ok, _ := m.cfg.Store.GetState("notes", "text"); ok {
				text = strings.TrimSpace(v)
			}
		}
		if text == "" {
			return []string{m.styles.hMuted.Render("(empty)")}
		}
		lines := wrapLines(text, w, maxLines)
		out := make([]string, 0, len(lines))
		for _, ln := range lines {
			out = append(out, m.styles.hMuted.Render(truncByWidth(ln, w)))
		}
		return out
	default:
		// Char tab: prefer cached {score} output (it contains more detail than GMCP),
		// otherwise fall back to our structured snapshot.
		if len(m.scoreLines) == 0 && m.cfg.Store != nil {
			if v, ok, _ := m.cfg.Store.GetState("tagblock", "score"); ok && strings.TrimSpace(v) != "" {
				m.scoreLines = strings.Split(v, "\n")
			}
		}
		if len(m.scoreLines) > 0 {
			return clipLines(m.scoreLines, maxLines, w)
		}

		// Fallback snapshot: show your stats (this should always "look different" so
		// you can confirm tab switching works even before EQ/Inv are populated).
		vw := max(6, min(14, w-18))
		lines := []string{
			fmt.Sprintf("HP %d/%d %s", m.hpCur, m.hpMax, meterKind(m.styles, "hp", m.hpCur, m.hpMax, vw)),
			fmt.Sprintf("MN %d/%d %s", m.mnCur, m.mnMax, meterKind(m.styles, "mn", m.mnCur, m.mnMax, vw)),
			fmt.Sprintf("MV %d/%d %s", m.mvCur, m.mvMax, meterKind(m.styles, "mv", m.mvCur, m.mvMax, vw)),
			"",
			fmt.Sprintf("STR %s  INT %s  WIS %s", itoa0(m.str), itoa0(m.intel), itoa0(m.wis)),
			fmt.Sprintf("DEX %s  CON %s  LCK %s", itoa0(m.dex), itoa0(m.con), itoa0(m.luck)),
			fmt.Sprintf("HR/DR %s/%s", itoa0(m.hr), itoa0(m.dr)),
		}
		return clipLines(lines, maxLines, w)
	}
}

func meter(st styles, cur, maxv, width int) string {
	if width <= 0 {
		width = 10
	}
	if cur < 0 {
		cur = 0
	}
	if maxv < 0 {
		maxv = 0
	}
	if maxv > 0 && cur > maxv {
		cur = maxv
	}
	fill := 0
	if maxv > 0 {
		fill = int(float64(cur) / float64(maxv) * float64(width))
	}
	if fill < 0 {
		fill = 0
	}
	if fill > width {
		fill = width
	}
	fillStyle := st.barHPGood
	if maxv > 0 {
		p := float64(cur) / float64(maxv)
		if p < 0.25 {
			fillStyle = st.barHPBad
		} else if p < 0.55 {
			fillStyle = st.barHPWarn
		}
	}
	return fillStyle.Render(strings.Repeat("█", fill)) + st.barBack.Render(strings.Repeat("░", width-fill))
}

func meterKind(st styles, kind string, cur, maxv, width int) string {
	switch kind {
	case "hp":
		return meterWith(st.barHP, st.barBack, cur, maxv, width)
	case "mn":
		return meterWith(st.barMana, st.barBack, cur, maxv, width)
	case "mv":
		return meterWith(st.barMoves, st.barBack, cur, maxv, width)
	default:
		return meterWith(st.barHP, st.barBack, cur, maxv, width)
	}
}

func meterWith(fillStyle, backStyle lipgloss.Style, cur, maxv, width int) string {
	if width <= 0 {
		width = 10
	}
	if cur < 0 {
		cur = 0
	}
	if maxv < 0 {
		maxv = 0
	}
	if maxv > 0 && cur > maxv {
		cur = maxv
	}
	fill := 0
	if maxv > 0 {
		fill = int(float64(cur) / float64(maxv) * float64(width))
	}
	if fill < 0 {
		fill = 0
	}
	if fill > width {
		fill = width
	}
	return fillStyle.Render(strings.Repeat("█", fill)) + backStyle.Render(strings.Repeat("░", width-fill))
}

func padRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if len(s) >= w {
		return s[:w]
	}
	return s + strings.Repeat(" ", w-len(s))
}

func (m *Model) renderSidebar() string {
	kv := func(k, v string) string {
		key := m.styles.key.Render(k)
		val := m.styles.val.Render(v)
		return fmt.Sprintf("%s %s", key, val)
	}

	lines := []string{
		m.styles.secTitle.Render("Room"),
		kv("name:", scrubEmpty(m.roomName)),
		kv("zone:", scrubEmpty(m.roomZone)),
		"",
		m.styles.secTitle.Render("Character"),
		kv("level:", itoa0(m.level)),
		kv("tnl:", itoa0(m.tnl)),
		kv("align:", itoa0(m.align)),
		kv("state:", scrubEmpty(m.state)),
		kv("pos:", scrubEmpty(m.pos)),
		kv("enemy:", scrubEmpty(m.enemy)),
		kv("h/t:", fmt.Sprintf("%s/%s", itoa0(m.hunger), itoa0(m.thirst))),
		"",
		m.styles.secTitle.Render("Stats"),
		kv("str:", itoa0(m.str)),
		kv("int:", itoa0(m.intel)),
		kv("wis:", itoa0(m.wis)),
		kv("dex:", itoa0(m.dex)),
		kv("con:", itoa0(m.con)),
		kv("luck:", itoa0(m.luck)),
		kv("hr/dr:", fmt.Sprintf("%s/%s", itoa0(m.hr), itoa0(m.dr))),
	}

	if strings.TrimSpace(m.lastStatsTag) != "" {
		lines = append(lines,
			"",
			m.styles.secTitle.Render("{stats}"),
			m.styles.hMuted.Render(trunc(m.lastStatsTag, 220)),
		)
	}

	return strings.Join(lines, "\n")
}

func (m *Model) renderFooter() string {
	w := m.width
	if w <= 0 {
		w = 80
	}

	// Narrow-terminal footer: 3 lines vitals only (no input; input is in ROOM header).
	leftW := w
	vw := max(8, min(18, leftW-16))
	hpVal := fmt.Sprintf("%d/%d", m.hpCur, m.hpMax)
	mnVal := fmt.Sprintf("%d/%d", m.mnCur, m.mnMax)
	mvVal := fmt.Sprintf("%d/%d", m.mvCur, m.mvMax)
	valW := max(lipgloss.Width(hpVal), max(lipgloss.Width(mnVal), lipgloss.Width(mvVal)))

	vitalLine := func(label, val, meterStr string) string {
		// Ensure the meter column lines up across HP/MN/MV.
		pv := padToWidthVisible(m.styles.val.Render(val), valW)
		return fmt.Sprintf("%s %s %s", m.styles.secTitle.Render(label), pv, meterStr)
	}

	vitals := []string{
		vitalLine("HP", hpVal, meterKind(m.styles, "hp", m.hpCur, m.hpMax, vw)),
		vitalLine("MN", mnVal, meterKind(m.styles, "mn", m.mnCur, m.mnMax, vw)),
		vitalLine("MV", mvVal, meterKind(m.styles, "mv", m.mvCur, m.mvMax, vw)),
	}

	lines := make([]string, 0, 4)
	for i := 0; i < 3; i++ {
		l := padToWidthVisible(truncByWidth(vitals[i], leftW), leftW)
		lines = append(lines, l)
	}

	return strings.Join(lines, "\n")
}

func (m *Model) renderRightFooter() string {
	// Right-side bottom bar (wide terminal mode). Must be exactly rightFooterH lines.
	if m.rightFooterH <= 0 {
		return ""
	}
	outerW := m.rightW + 2
	if outerW <= 0 {
		outerW = 44
	}

	// Single line: compact stats (mini box), right-aligned.
	statsInner := strings.Join([]string{
		m.styles.key.Render("Lvl") + " " + m.styles.val.Render(itoa0(m.level)),
		m.styles.key.Render("TNL") + " " + m.styles.val.Render(itoa0(m.tnl)),
		m.styles.key.Render("Aln") + " " + m.styles.val.Render(itoa0(m.align)),
		m.styles.key.Render("Gold") + " " + m.styles.val.Render(itoa0(m.gold)),
		m.styles.key.Render("Bank") + " " + m.styles.val.Render(itoa0(m.bank)),
		m.styles.key.Render("QP") + " " + m.styles.val.Render(itoa0(m.qp)),
	}, "  ")
	// miniBox has 2 border cols + 2 padding cols = 4 cols overhead.
	statsBox := m.styles.miniBox.Render(truncByWidth(statsInner, max(0, outerW-4)))
	statsBoxW := lipgloss.Width(statsBox)
	pad := outerW - statsBoxW
	if pad < 0 {
		pad = 0
	}
	statsLine := strings.Repeat(" ", pad) + statsBox
	statsLine = padToWidthVisible(truncByWidth(statsLine, outerW), outerW)

	// Ensure exactly 1 line.
	return statsLine
}

func (m *Model) renderVitalsCompact(maxW int) string {
	if maxW <= 0 {
		return ""
	}
	// Keep compact and stable width.
	hp := fmt.Sprintf("HP[%s] %d/%d", meterKind(m.styles, "hp", m.hpCur, m.hpMax, 10), m.hpCur, m.hpMax)
	mn := fmt.Sprintf("MN[%s] %d/%d", meterKind(m.styles, "mn", m.mnCur, m.mnMax, 10), m.mnCur, m.mnMax)
	mv := fmt.Sprintf("MV[%s] %d/%d", meterKind(m.styles, "mv", m.mvCur, m.mvMax, 10), m.mvCur, m.mvMax)
	s := hp + "  " + mn + "  " + mv
	return truncByWidth(s, maxW)
}

func padToWidthVisible(s string, w int) string {
	if w <= 0 {
		return ""
	}
	cur := lipgloss.Width(s)
	if cur == w {
		return s
	}
	if cur > w {
		return truncByWidth(s, w)
	}
	return s + strings.Repeat(" ", w-cur)
}

func truncByWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	// Simple rune-based truncation; fine for our own ASCII output and lipgloss styles.
	out := make([]rune, 0, len(s))
	for _, r := range s {
		out = append(out, r)
		if lipgloss.Width(string(out)) >= w {
			break
		}
	}
	res := string(out)
	// Ensure we don't exceed width.
	for lipgloss.Width(res) > w && len(res) > 0 {
		res = string([]rune(res)[:len([]rune(res))-1])
	}
	return res
}

func truncANSIByWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))

	vis := 0
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		// Preserve ANSI CSI sequences (ESC [ ... finalByte) without counting width.
		if r == 0x1b && i+1 < len(rs) && rs[i+1] == '[' {
			out.WriteRune(r)
			i++
			out.WriteRune('[')
			for i+1 < len(rs) {
				i++
				out.WriteRune(rs[i])
				// End on the usual CSI final bytes.
				if rs[i] >= '@' && rs[i] <= '~' {
					break
				}
			}
			continue
		}

		rw := lipgloss.Width(string(r))
		if vis+rw > w {
			break
		}
		out.WriteRune(r)
		vis += rw
		if vis >= w {
			break
		}
	}
	// Reset styling to avoid "color bleed" when truncating mid-sequence.
	out.WriteString("\x1b[0m")
	return out.String()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (m *Model) setChatTab(i int) {
	if len(m.chatTabs) == 0 {
		m.chatTab = 0
		return
	}
	if i < 0 {
		i = 0
	}
	if i >= len(m.chatTabs) {
		i = len(m.chatTabs) - 1
	}
	m.chatTab = i
	m.refreshViewport()
}

func (m *Model) setSideTab(i int) {
	if len(m.sideTabs) == 0 {
		m.sideTab = 0
		return
	}
	if i < 0 {
		i = 0
	}
	if i >= len(m.sideTabs) {
		i = len(m.sideTabs) - 1
	}
	m.sideTab = i
}

func (m *Model) setSideTabByName(name string) {
	for i, t := range m.sideTabs {
		if t == name {
			m.sideTab = i
			return
		}
	}
}

func (m *Model) refreshViewport() {
	// Update viewport content based on current chat tab.
	key := "All"
	if len(m.chatTabs) > 0 && m.chatTab >= 0 && m.chatTab < len(m.chatTabs) {
		key = m.chatTabs[m.chatTab]
	}
	switch key {
	case "All":
		m.vp.SetContent(m.content)
	default:
		m.vp.SetContent(m.chanContent[key])
	}
	m.vp.GotoBottom()
}

func (m *Model) appendToChannel(tab string, line string) {
	if m.chanLines == nil || m.chanContent == nil {
		return
	}
	ls := m.chanLines[tab]
	ls = append(ls, line)
	if len(ls) > 8000 {
		ls = ls[len(ls)-8000:]
		// Rebuild content on trim.
		m.chanContent[tab] = strings.Join(ls, "\n") + "\n"
	} else {
		m.chanContent[tab] += line + "\n"
	}
	m.chanLines[tab] = ls
}

func classifyChatTab(line string) string {
	s := strings.ToLower(strings.TrimSpace(line))
	if s == "" {
		return ""
	}
	// Aardwolf channel lines vary with settings; keep this intentionally loose.
	if strings.Contains(s, " tells you") || strings.Contains(s, " you tell ") || strings.Contains(s, "whispers") || strings.Contains(s, " whisper") {
		return "Tells/Whispers/"
	}
	if strings.Contains(s, "clan:") || strings.HasPrefix(s, "[clan") {
		return "Clan"
	}
	if strings.Contains(s, "newbie") || strings.HasPrefix(s, "[newbie") || strings.HasPrefix(s, "newbie:") {
		return "Newbie"
	}
	// Combat spam (best-effort).
	if strings.Contains(s, " hits ") || strings.Contains(s, " attacks ") || strings.Contains(s, " you dodge") {
		return "Battle"
	}
	// Anything else that looks like a channel goes into Other.
	if strings.Contains(s, "gossip:") || strings.HasPrefix(s, "[gossip") ||
		strings.Contains(s, "auction:") || strings.HasPrefix(s, "[auction") ||
		strings.HasPrefix(s, "info:") || strings.Contains(s, "[info]") ||
		strings.HasPrefix(s, "you say") || strings.Contains(s, " says,") {
		return "Other"
	}
	return ""
}

func clipLines(src []string, maxLines, w int) []string {
	if maxLines <= 0 {
		return []string{}
	}
	if len(src) > maxLines {
		src = src[len(src)-maxLines:]
	}
	out := make([]string, 0, len(src))
	for _, ln := range src {
		out = append(out, truncANSIByWidth(ln, w))
	}
	return out
}

func stripANSILines(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, ln := range in {
		out = append(out, stripANSI(ln))
	}
	return out
}

func wrapLines(s string, w, maxLines int) []string {
	if maxLines <= 0 {
		return []string{}
	}
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r", ""))
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return []string{"(no description yet)"}
	}
	if w <= 0 {
		return []string{}
	}

	words := strings.Fields(s)
	out := make([]string, 0, min(maxLines, 8))
	var cur strings.Builder
	curW := 0

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		out = append(out, truncByWidth(cur.String(), w))
		cur.Reset()
		curW = 0
	}

	for _, word := range words {
		ww := lipgloss.Width(word)
		if ww > w {
			// Break long tokens.
			for len(word) > 0 {
				if len(out) >= maxLines {
					return out
				}
				chunk := truncByWidth(word, w)
				out = append(out, chunk)
				word = strings.TrimPrefix(word, chunk)
			}
			continue
		}

		needSep := cur.Len() > 0
		if needSep && curW+1+ww > w {
			flush()
		}
		if len(out) >= maxLines {
			break
		}
		if cur.Len() == 0 {
			cur.WriteString(word)
			curW = ww
		} else {
			cur.WriteByte(' ')
			cur.WriteString(word)
			curW += 1 + ww
		}
	}
	if len(out) < maxLines {
		flush()
	}
	if len(out) == 0 {
		out = append(out, truncByWidth(s, w))
	}
	if len(out) > maxLines {
		out = out[:maxLines]
	}
	return out
}

func wrapLinesCount(s string, w int) int {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r", ""))
	if s == "" {
		return 1
	}
	s = strings.ReplaceAll(s, "\n", " ")
	if w <= 0 {
		return 1
	}

	words := strings.Fields(s)
	if len(words) == 0 {
		return 1
	}
	lines := 1
	curW := 0
	for _, word := range words {
		ww := lipgloss.Width(word)
		if ww > w {
			if curW != 0 {
				lines++
				curW = 0
			}
			chunks := (ww + (w - 1)) / w
			lines += chunks - 1
			rem := ww % w
			if rem == 0 {
				curW = w
			} else {
				curW = rem
			}
			continue
		}
		if curW == 0 {
			curW = ww
			continue
		}
		if curW+1+ww > w {
			lines++
			curW = ww
			continue
		}
		curW += 1 + ww
	}
	if lines < 1 {
		lines = 1
	}
	return lines
}

func (m *Model) appendLocal(s string) {
	m.appendLineWithSource(m.styles.hMuted.Render(s), false)
}

func (m *Model) appendMudLine(line string) {
	m.appendLineWithSource(line, true)
}

func (m *Model) appendLine(line string) {
	m.appendLineWithSource(line, true)
}

func (m *Model) appendLineWithSource(line string, fromMud bool) {
	// Naive password prompt detection to suppress the *next* input line.
	// (Telnet ECHO handling varies per server; this is a pragmatic guard.)
	low := strings.ToLower(stripANSI(line))
	if strings.Contains(low, "password:") || strings.Contains(low, "enter your password") {
		m.secretNext = true
	}

	// If the server echoes passwords, suppress the matching line once.
	if m.lastSecret != "" && strings.TrimSpace(stripANSI(line)) == strings.TrimSpace(m.lastSecret) {
		m.lastSecret = ""
		return
	}

	// Suppress adjacent duplicates that can occur due to prompt flush timing.
	if line == m.lastLine && !m.lastLineAt.IsZero() && time.Since(m.lastLineAt) < 150*time.Millisecond {
		return
	}
	m.lastLine = line
	m.lastLineAt = time.Now()

	raw := stripANSI(line)
	tab := classifyChatTab(raw)

	// Append to "All" only if not represented by another tab/window.
	if m.includeInAll(raw, tab) {
		m.lines = append(m.lines, line)
		if len(m.lines) > 20000 {
			// Keep memory bounded; oldest scrollback is dropped.
			m.lines = m.lines[len(m.lines)-20000:]
			m.rebuildContent()
		} else {
			m.content += line + "\n"
		}
	}

	// Best-effort chat channel classification into tabbed buffers.
	if tab != "" && tab != "All" {
		m.appendToChannel(tab, line)
	}
	if fromMud {
		m.appendToChannel("Raw", line)
	}

	m.refreshViewport()
	if m.cfg.Store != nil {
		m.cfg.Store.LogLine("in", raw)
	}
	m.logCon(raw)
}

func (m *Model) includeInAll(raw, tab string) bool {
	if tab != "" && tab != "All" {
		// Chat/channel lines are shown in their dedicated chat tabs.
		return false
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return true
	}
	ls := strings.ToLower(s)

	// Map block/frame lines are rendered in the map window.
	if ls == "<mapstart>" || ls == "<mapend>" || reMapRow.MatchString(s) || reMapTopAxis.MatchString(s) {
		return false
	}
	// Room metadata lines are rendered in the room window.
	if strings.HasPrefix(ls, "exits:") || strings.HasPrefix(ls, "chars:") || strings.HasPrefix(ls, "objs:") {
		return false
	}
	// Tick/vitals telemetry is represented by footer/panels.
	if strings.Contains(ls, "--> tick <--") || reTickVitals.MatchString(ls) {
		return false
	}
	// Startup/system ceremony lines that add noise to All.
	if strings.Contains(ls, "daily blessing") {
		return false
	}
	// Avoid duplicating the room title line in All when room header already shows it.
	if rn := strings.TrimSpace(stripANSI(m.roomName)); rn != "" && strings.EqualFold(rn, s) {
		return false
	}

	return true
}

func (m *Model) rebuildContent() {
	// This is called rarely (only when trimming or hydrating).
	m.content = strings.Join(m.lines, "\n") + "\n"
	m.vp.SetContent(m.content)
}

func (m *Model) handleSlash(cmd string) tea.Cmd {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "/q", "/quit", "/exit":
		m.closeConn()
		return tea.Quit
	case "/help":
		m.appendLocal("commands: /help /quit /connect host:port /reconnect (ctrl+r)")
		return nil
	case "/debug":
		m.appendLocal(fmt.Sprintf("debug: size=%dx%d vp=%dx%d connected=%v", m.width, m.height, m.vp.Width, m.vp.Height, m.connected))
		return nil
	}
	if strings.HasPrefix(strings.ToLower(cmd), "/connect ") {
		arg := strings.TrimSpace(cmd[len("/connect "):])
		if arg == "" {
			m.appendLocal("usage: /connect host:port")
			return nil
		}
		m.addr = arg
		return m.connectCmd(ConnectMsg{Addr: arg, Timeout: 10 * time.Second})
	}
	if strings.ToLower(cmd) == "/reconnect" {
		return m.connectCmd(ConnectMsg{Addr: m.addr, Timeout: 10 * time.Second})
	}
	m.appendLocal("unknown command: " + cmd)
	return nil
}

func (m *Model) connectCmd(msg ConnectMsg) tea.Cmd {
	return func() tea.Msg {
		m.closeConn()
		m.gmcpEnabled = false
		m.gmcpHelloSent = false
		m.inGame = false

		d := net.Dialer{Timeout: msg.Timeout}
		conn, err := d.Dial("tcp", msg.Addr)
		if err != nil {
			return DisconnectedMsg{Err: err}
		}

		m.connMu.Lock()
		m.conn = conn
		m.connMu.Unlock()
		m.connected = true
		m.addr = msg.Addr

		// Start I/O loops.
		go m.readLoop(conn)
		go m.writeLoop(conn)

		// Basic negotiation requests.
		m.enqueue(telnet.Command(telnet.WILL, telnet.OPT_GMCP))
		m.enqueue(telnet.Command(telnet.WILL, telnet.OPT_NAWS))
		m.enqueue(telnet.Command(telnet.WILL, telnet.OPT_TTYPE))
		m.sendNAWS()

		return ConnectedMsg{Addr: msg.Addr}
	}
}

func (m *Model) closeConn() {
	m.connMu.Lock()
	defer m.connMu.Unlock()
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
}

func (m *Model) enqueue(b []byte) {
	select {
	case m.writeC <- b:
	default:
		// Drop if backed up; UI should remain responsive.
	}
}

func (m *Model) sendLine(s string) {
	m.appendLocal("> " + s)
	if m.cfg.Store != nil {
		m.cfg.Store.LogLine("out", s)
	}
	// Hint: if you type eq/inv, those outputs arrive as {equip}/{inventory} blocks
	// and will populate the matching tabs when parsed.
	m.enqueue([]byte(s + "\r\n"))
}

func (m *Model) sendNAWS() {
	if !m.connected || m.width <= 0 || m.height <= 0 {
		return
	}
	w := byteClamp16(m.width)
	h := byteClamp16(m.height)
	// NAWS: 2 bytes width, 2 bytes height, network byte order.
	payload := []byte{byte(w >> 8), byte(w), byte(h >> 8), byte(h)}
	m.enqueue(telnet.Subneg(telnet.OPT_NAWS, payload))
}

func (m *Model) readLoop(conn net.Conn) {
	defer func() {
		m.progSend(DisconnectedMsg{Err: nil})
	}()

	p := telnet.NewParser()
	r := bufio.NewReaderSize(conn, 64*1024)

	var lineBuf strings.Builder
	var ts aardwolf.TagStream

	for {
		// Many MUD prompts do not end with '\n'. Use short read deadlines and
		// flush the current buffer on timeout so prompts become visible.
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		chunk := make([]byte, 4096)
		n, err := r.Read(chunk)
		if n > 0 {
			data, events, perr := p.Feed(chunk[:n])
			if perr != nil {
				m.progSend(ErrMsg{Err: perr})
			}
			for _, ev := range events {
				m.handleTelnetEvent(ev)
			}

			if len(data) > 0 {
				// Split by LF for display.
				for _, b := range data {
					if b == '\r' {
						continue
					}
					if b == '\n' {
						s := strings.TrimRight(lineBuf.String(), "\x00")
						lineBuf.Reset()
						if lineEv, blockEv, pass := ts.Feed(s); blockEv != nil {
							m.progSend(TagBlockMsg{Tag: blockEv.Tag, Lines: blockEv.Lines, Raw: blockEv.Raw})
						} else if lineEv != nil {
							m.progSend(TagMsg{Tag: lineEv.Tag, Payload: lineEv.Payload, RawLine: lineEv.RawLine})
						} else if pass && s != "" {
							m.progSend(LineMsg{Line: s})
						} else if pass {
							m.progSend(LineMsg{Line: ""})
						}
						continue
					}
					lineBuf.WriteByte(byte(b))
				}
			}
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if lineBuf.Len() > 0 {
					s := strings.TrimRight(lineBuf.String(), "\x00")
					lineBuf.Reset()
					if lineEv, blockEv, pass := ts.Feed(s); blockEv != nil {
						m.progSend(TagBlockMsg{Tag: blockEv.Tag, Lines: blockEv.Lines, Raw: blockEv.Raw})
					} else if lineEv != nil {
						m.progSend(TagMsg{Tag: lineEv.Tag, Payload: lineEv.Payload, RawLine: lineEv.RawLine})
					} else if pass {
						m.progSend(LineMsg{Line: s})
					}
				}
				continue
			}
			m.progSend(DisconnectedMsg{Err: err})
			return
		}
	}
}

func (m *Model) handleTelnetEvent(ev telnet.Event) {
	switch ev.Type {
	case telnet.EventCommand:
		m.handleNegotiation(ev.Command, ev.Option)
	case telnet.EventSubnegotiation:
		if ev.SBOption == telnet.OPT_GMCP {
			msg := gmcp.Parse(ev.SBData)
			if msg.Module != "" {
				if m.cfg.Store != nil {
					m.cfg.Store.LogGMCP(msg.Module, msg.Raw)
				}
				m.progSend(GMCPMsg{Module: msg.Module, Raw: msg.Raw, JSON: msg.JSON})
			}
		}
		// TTYPE / NAWS subnegs are handled by negotiation path when the server asks.
	}
}

func (m *Model) handleNegotiation(cmd, opt byte) {
	// Conservative policy: agree only to known options.
	switch cmd {
	case telnet.DO:
		// Server asks us to perform option.
		switch opt {
		case telnet.OPT_GMCP, telnet.OPT_NAWS, telnet.OPT_TTYPE, telnet.OPT_SUPPRESS_GO_AHEAD:
			m.enqueue(telnet.Command(telnet.WILL, opt))
			if opt == telnet.OPT_GMCP {
				m.progSend(GMCPEnabledMsg{})
			}
			if opt == telnet.OPT_TTYPE {
				// Respond with terminal type: IAC SB TTYPE IS "xterm-256color" IAC SE
				// TTYPE subneg: 0 = IS, 1 = SEND
				payload := append([]byte{0}, []byte("xterm-256color")...)
				m.enqueue(telnet.Subneg(telnet.OPT_TTYPE, payload))
			}
		default:
			m.enqueue(telnet.Command(telnet.WONT, opt))
		}
	case telnet.DONT:
		// Server says stop performing; acknowledge with WONT.
		m.enqueue(telnet.Command(telnet.WONT, opt))
	case telnet.WILL:
		// Server says it will do option; we DO only for the ones we can handle.
		switch opt {
		case telnet.OPT_ECHO, telnet.OPT_SUPPRESS_GO_AHEAD, telnet.OPT_GMCP:
			m.enqueue(telnet.Command(telnet.DO, opt))
			if opt == telnet.OPT_GMCP {
				m.progSend(GMCPEnabledMsg{})
			}
		default:
			m.enqueue(telnet.Command(telnet.DONT, opt))
		}
	case telnet.WONT:
		// Server refuses option; send DONT.
		m.enqueue(telnet.Command(telnet.DONT, opt))
	}
}

func (m *Model) sendGMCPHelloAndSupports() bool {
	if !m.connected || !m.gmcpEnabled || m.gmcpHelloSent {
		return false
	}
	m.gmcpHelloSent = true

	for _, p := range aardwolf.GMCPHandshakePayloads("aardwolf-go-client", "0.1") {
		m.enqueue(telnet.Subneg(telnet.OPT_GMCP, p))
	}
	return true
}

func (m *Model) writeLoop(conn net.Conn) {
	for b := range m.writeC {
		if len(b) == 0 {
			continue
		}
		_, err := conn.Write(b)
		if err != nil {
			m.progSend(DisconnectedMsg{Err: err})
			return
		}
	}
}

func (m *Model) progSend(msg tea.Msg) {
	m.progMu.Lock()
	p := m.prog
	m.progMu.Unlock()
	if p == nil {
		return
	}
	p.Send(msg)
}

func (m *Model) onGMCP(msg GMCPMsg) {
	// Persist latest GMCP payload per-module for offline inspection/debugging.
	if m.cfg.Store != nil && msg.Module != "" {
		m.cfg.Store.SetState("gmcp", msg.Module, msg.Raw)
	}

	// Don't treat pre-login banners (ASCII art, splash screens) as in-game output.
	// Once we see real game-state messages, unlock in-game-only features like map capture.
	if !m.inGame {
		if strings.HasPrefix(msg.Module, "char.") ||
			strings.HasPrefix(msg.Module, "room.") ||
			strings.HasPrefix(msg.Module, "group") ||
			msg.Module == "comm.quest" {
			m.inGame = true
			m.appendLocal("[state] in-game")
		}
	}

	switch msg.Module {
	case "char.status":
		m.applyCharStatus(msg.JSON)
	case "char.stats":
		m.applyCharStats(msg.JSON)
	case "char.vitals":
		m.applyCharVitals(msg.JSON)
	case "char.maxstats":
		m.applyCharMaxstats(msg.JSON)
	case "char.worth":
		m.applyCharWorth(msg.JSON, msg.Raw)
	case "comm.quest":
		if m.cfg.Store != nil {
			m.cfg.Store.LogQuest("gmcp", "comm.quest", msg.Raw)
			m.cfg.Store.SetState("quest", "comm.quest", msg.Raw)
		}
	case "comm.tick":
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("tick", "comm.tick", msg.Raw)
		}
	case "room.info":
		m.applyRoomInfo(msg.JSON)
	default:
		if strings.HasPrefix(msg.Module, "group") {
			m.applyGroup(msg.JSON, msg.Raw)
		}
	}
}

func (m *Model) applyCharMaxstats(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	obj = lowerKeys(obj)

	// Common keys: maxhp/maxmana/maxmoves. Some variants exist.
	if mx := asInt(obj["maxhp"], -1); mx >= 0 {
		m.hpMax = mx
	}
	if mx := asInt(obj["hpmax"], -1); mx >= 0 {
		m.hpMax = mx
	}
	if mx := asInt(obj["maxmana"], -1); mx >= 0 {
		m.mnMax = mx
	}
	if mx := asInt(obj["manamax"], -1); mx >= 0 {
		m.mnMax = mx
	}
	if mx := asInt(obj["maxmoves"], -1); mx >= 0 {
		m.mvMax = mx
	}
	if mx := asInt(obj["movesmax"], -1); mx >= 0 {
		m.mvMax = mx
	}

	// Occasionally max values can come as "924/924" style; accept that too.
	if _, mx, ok := asSlashPair(obj["hp"]); ok && mx > 0 {
		m.hpMax = mx
	}
	if _, mx, ok := asSlashPair(obj["mana"]); ok && mx > 0 {
		m.mnMax = mx
	}
	if _, mx, ok := asSlashPair(obj["moves"]); ok && mx > 0 {
		m.mvMax = mx
	}

	if m.cfg.Store != nil {
		m.cfg.Store.SetState("char", "maxhp", itoa0(m.hpMax))
		m.cfg.Store.SetState("char", "maxmana", itoa0(m.mnMax))
		m.cfg.Store.SetState("char", "maxmoves", itoa0(m.mvMax))
	}
}

func (m *Model) applyCharWorth(v any, raw string) {
	// Persist raw worth payload and best-effort extract a few key fields.
	if m.cfg.Store != nil && raw != "" {
		m.cfg.Store.SetState("char", "worth.raw", raw)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	if m.cfg.Store == nil {
		return
	}
	// Common fields seen across MUDs; Aardwolf may include more.
	if n := asInt(obj["gold"], -1); n >= 0 {
		m.cfg.Store.SetState("char", "gold", itoa0(n))
		m.gold = n
	}
	if n := asInt(obj["bank"], -1); n >= 0 {
		m.cfg.Store.SetState("char", "bank", itoa0(n))
		m.bank = n
	}
	if n := asInt(obj["qp"], -1); n >= 0 {
		m.cfg.Store.SetState("char", "qp", itoa0(n))
		m.qp = n
	}
	if n := asInt(obj["trains"], -1); n >= 0 {
		m.cfg.Store.SetState("char", "trains", itoa0(n))
	}
	if n := asInt(obj["practices"], -1); n >= 0 {
		m.cfg.Store.SetState("char", "practices", itoa0(n))
	}
}

func (m *Model) applyGroup(v any, raw string) {
	if m.cfg.Store != nil {
		if raw != "" {
			m.cfg.Store.SetState("group", "raw", raw)
		}
		// Best-effort: if we can find member names, log them individually.
		if obj, ok := v.(map[string]any); ok {
			if ms, ok := obj["members"].([]any); ok {
				for _, it := range ms {
					if mem, ok := it.(map[string]any); ok {
						if name, _ := mem["name"].(string); name != "" {
							m.cfg.Store.LogGroupMember(name, raw)
						}
					}
				}
			}
		}
	}
}

func (m *Model) applyCharVitals(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	obj = lowerKeys(obj)

	// Aardwolf/clients vary in key naming. Accept a few common variants and also
	// handle nested payloads like {"hp":{"cur":1,"max":2}}.
	if cur, max, ok := extractCurMax(obj,
		[]string{"hp", "health", "curhp", "h"},
		[]string{"maxhp", "hpmax", "max_hp", "hmax", "maxhealth"},
	); ok {
		if cur >= 0 {
			m.hpCur = cur
		}
		if max >= 0 {
			m.hpMax = max
		}
	}
	if cur, max, ok := extractCurMax(obj,
		[]string{"mana", "mn", "mp", "curmana"},
		[]string{"maxmana", "manamax", "max_mana", "maxmn", "maxmp"},
	); ok {
		if cur >= 0 {
			m.mnCur = cur
		}
		if max >= 0 {
			m.mnMax = max
		}
	}
	if cur, max, ok := extractCurMax(obj,
		[]string{"moves", "mv", "move", "curmoves"},
		[]string{"maxmoves", "movesmax", "max_moves", "maxmv"},
	); ok {
		if cur >= 0 {
			m.mvCur = cur
		}
		if max >= 0 {
			m.mvMax = max
		}
	}

	if m.cfg.Store != nil {
		m.cfg.Store.SetState("char", "hp", itoa0(m.hpCur))
		m.cfg.Store.SetState("char", "maxhp", itoa0(m.hpMax))
		m.cfg.Store.SetState("char", "mana", itoa0(m.mnCur))
		m.cfg.Store.SetState("char", "maxmana", itoa0(m.mnMax))
		m.cfg.Store.SetState("char", "moves", itoa0(m.mvCur))
		m.cfg.Store.SetState("char", "maxmoves", itoa0(m.mvMax))
	}
}

func extractCurMax(obj map[string]any, curKeys, maxKeys []string) (cur int, max int, ok bool) {
	cur = -1
	max = -1

	// 1) Try nested format: key -> {cur,max}
	for _, k := range append(append([]string{}, curKeys...), maxKeys...) {
		if v, exists := obj[k]; exists {
			if m, ok2 := v.(map[string]any); ok2 {
				c := asInt(m["cur"], -1)
				if c < 0 {
					c = asInt(m["current"], -1)
				}
				mx := asInt(m["max"], -1)
				if mx < 0 {
					mx = asInt(m["maximum"], -1)
				}
				if c >= 0 || mx >= 0 {
					return c, mx, true
				}
			}
		}
	}

	// 2) Flat keys.
	for _, k := range curKeys {
		if v, exists := obj[k]; exists {
			if c, mx, ok2 := asSlashPair(v); ok2 {
				cur, max = c, mx
				return cur, max, true
			}
			cur = asInt(v, -1)
			if cur >= 0 || max >= 0 {
				ok = true
				break
			}
		}
	}
	for _, k := range maxKeys {
		if v, exists := obj[k]; exists {
			if _, mx, ok2 := asSlashPair(v); ok2 {
				max = mx
				ok = true
				break
			}
			max = asInt(v, -1)
			if max >= 0 {
				ok = true
				break
			}
		}
	}
	return cur, max, ok
}

func asSlashPair(v any) (cur int, max int, ok bool) {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		// Common case: "924/924"
		if strings.Contains(s, "/") {
			var a, b int
			// Allow whitespace.
			_, err := fmt.Sscanf(s, "%d/%d", &a, &b)
			if err == nil {
				return a, b, true
			}
		}
	}
	return 0, 0, false
}

func lowerKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

func (m *Model) onTag(msg TagMsg) {
	// Persist raw tags for history + latest for quick lookup.
	if m.cfg.Store != nil {
		m.cfg.Store.LogTag(msg.Tag, msg.Payload, msg.RawLine)
		m.cfg.Store.SetState("tag", msg.Tag, msg.Payload)
	}
	m.logCon(stripANSI(msg.RawLine))

	// {stats} is especially useful as a universal fallback when GMCP isn't
	// available or is incomplete.
	if msg.Tag == "stats" {
		if !m.inGame {
			m.inGame = true
			m.appendLocal("[state] in-game")
		}
		m.lastStatsTag = msg.Payload
		fields := aardwolf.ParseStatsPayload(msg.Payload)
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("tag.stats", "raw", msg.Payload)
			m.cfg.Store.SetState("tag.stats", "fields", aardwolf.StatsFieldsJSON(fields))
		}
	}

	// Room name comes via {rname} (often more user-friendly than GMCP name).
	if msg.Tag == "rname" && strings.TrimSpace(msg.Payload) != "" {
		m.roomName = strings.TrimSpace(msg.Payload)
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("char", "room.name", m.roomName)
		}
	}
}

func trunc(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-3] + "..."
}

func (m *Model) onTagBlock(msg TagBlockMsg) {
	// Log raw + compact payload to DB/state.
	payload := strings.Join(msg.Lines, "\n")
	if m.cfg.Store != nil {
		m.cfg.Store.LogTag(msg.Tag, payload, msg.Raw)
		m.cfg.Store.SetState("tagblock", msg.Tag, payload)
	}
	m.logCon(stripANSI(msg.Raw))

	// Roomchars is a high-value block for “what's in the room”.
	if msg.Tag == "roomchars" {
		if !m.inGame {
			m.inGame = true
			m.appendLocal("[state] in-game")
		}
		m.appendLocal(fmt.Sprintf("[roomchars] %d lines", len(msg.Lines)))
	}

	// {rdesc} contains the full room description text.
	if msg.Tag == "rdesc" {
		desc := strings.TrimSpace(payload)
		if desc != "" {
			m.roomDesc = desc
			if m.cfg.Store != nil {
				m.cfg.Store.SetState("char", "room.desc", desc)
			}
			// The room box is sized dynamically based on description length.
			m.layout()
		}
	}

	// {equip} and {inventory} blocks are the most reliable way to populate the
	// EQ/Inv tabs (avoid capturing tick/stats noise).
	switch msg.Tag {
	case "equip":
		ls := append([]string(nil), msg.Lines...)
		for i := range ls {
			ls[i] = normalizeEquipSlotLine(ls[i])
		}
		m.eqLines = ls
		m.setSideTabByName("EQ")
	case "inventory":
		m.invLines = append([]string(nil), msg.Lines...)
		m.setSideTabByName("Inv")
	case "score":
		// The SCORE command output is tag-wrapped on Aardwolf and contains a lot
		// of high-value character info (race/class/wimpy/hitroll/damroll/etc).
		m.scoreLines = append([]string(nil), msg.Lines...)
	case "map", "automap":
		m.mapLines = normalizeMapBlockLines(msg.Lines)
	}
	// Prefer tagged map blocks if available.
	// (map handling intentionally removed)
}

func (m *Model) logCon(line string) {
	if m.cfg.ConLog == nil {
		return
	}
	// Keep it simple and compatible with “log capture”: plain lines, no timestamps.
	m.conLogMu.Lock()
	defer m.conLogMu.Unlock()
	_, _ = io.WriteString(m.cfg.ConLog, line+"\n")
}

func (m *Model) applyRoomInfo(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	if s, _ := obj["name"].(string); s != "" {
		m.roomName = s
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("char", "room.name", s)
		}
	}
	if s, _ := obj["zone"].(string); s != "" {
		m.roomZone = s
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("char", "room.zone", s)
		}
	}
	// Aardwolf's "details" tends to be room flags (e.g. "safe"), not the long description.
	if s, _ := obj["details"].(string); strings.TrimSpace(s) != "" {
		m.roomDetails = strings.TrimSpace(s)
		if m.cfg.Store != nil {
			m.cfg.Store.SetState("char", "room.details", m.roomDetails)
		}
	}
	// If the server provides a real description field, keep it too.
	for _, k := range []string{"desc", "description"} {
		if s, _ := obj[k].(string); strings.TrimSpace(s) != "" {
			m.roomDesc = s
			if m.cfg.Store != nil {
				m.cfg.Store.SetState("char", "room.desc", s)
			}
			break
		}
	}
}

func (m *Model) applyCharStatus(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	m.level = asInt(obj["level"], m.level)
	m.tnl = asInt(obj["tnl"], m.tnl)
	m.hunger = asInt(obj["hunger"], m.hunger)
	m.thirst = asInt(obj["thirst"], m.thirst)
	m.align = asInt(obj["align"], m.align)
	if s, _ := obj["pos"].(string); s != "" {
		m.pos = s
	}
	if s, _ := obj["enemy"].(string); s != "" {
		m.enemy = s
	} else {
		m.enemy = ""
	}
	if s, _ := obj["state"].(float64); s != 0 {
		// state sometimes numeric; keep in state string as number
		m.state = itoa0(int(s))
	}
	if s, _ := obj["state"].(string); s != "" {
		m.state = s
	}

	if m.cfg.Store != nil {
		m.cfg.Store.SetState("char", "level", itoa0(m.level))
		m.cfg.Store.SetState("char", "tnl", itoa0(m.tnl))
		m.cfg.Store.SetState("char", "align", itoa0(m.align))
		m.cfg.Store.SetState("char", "hunger", itoa0(m.hunger))
		m.cfg.Store.SetState("char", "thirst", itoa0(m.thirst))
		m.cfg.Store.SetState("char", "pos", scrubEmpty(m.pos))
		m.cfg.Store.SetState("char", "enemy", scrubEmpty(m.enemy))
		m.cfg.Store.SetState("char", "state", scrubEmpty(m.state))
	}
}

func (m *Model) applyCharStats(v any) {
	obj, ok := v.(map[string]any)
	if !ok {
		return
	}
	m.str = asInt(obj["str"], m.str)
	m.intel = asInt(obj["int"], m.intel)
	m.wis = asInt(obj["wis"], m.wis)
	m.dex = asInt(obj["dex"], m.dex)
	m.con = asInt(obj["con"], m.con)
	m.luck = asInt(obj["luck"], m.luck)
	m.hr = asInt(obj["hr"], m.hr)
	m.dr = asInt(obj["dr"], m.dr)

	if m.cfg.Store != nil {
		m.cfg.Store.SetState("char", "str", itoa0(m.str))
		m.cfg.Store.SetState("char", "int", itoa0(m.intel))
		m.cfg.Store.SetState("char", "wis", itoa0(m.wis))
		m.cfg.Store.SetState("char", "dex", itoa0(m.dex))
		m.cfg.Store.SetState("char", "con", itoa0(m.con))
		m.cfg.Store.SetState("char", "luck", itoa0(m.luck))
		m.cfg.Store.SetState("char", "hr", itoa0(m.hr))
		m.cfg.Store.SetState("char", "dr", itoa0(m.dr))
	}
}

func asInt(v any, def int) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case string:
		// best-effort
		var n int
		_, err := fmt.Sscanf(t, "%d", &n)
		if err == nil {
			return n
		}
	}
	return def
}

func itoa0(n int) string {
	if n == 0 {
		return "0"
	}
	return fmt.Sprintf("%d", n)
}

func scrubEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func stripANSI(s string) string {
	// Cheap stripping: remove ESC[...] sequences.
	// Enough for DB storage; keep display raw elsewhere.
	out := make([]rune, 0, len(s))
	inEsc := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !inEsc {
			if c == 0x1b {
				inEsc = true
				continue
			}
			out = append(out, rune(c))
			continue
		}
		// in escape: consume until 'm' or a letter.
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			inEsc = false
		}
	}
	return string(out)
}

func byteClamp16(n int) uint16 {
	if n < 0 {
		return 0
	}
	if n > 65535 {
		return 65535
	}
	return uint16(n)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
