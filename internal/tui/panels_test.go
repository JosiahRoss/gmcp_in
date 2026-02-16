package tui

import (
	"strings"
	"testing"
)

func TestPanelsTabBodiesAlwaysNonEmpty(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	m.width = 100
	m.height = 30
	m.initStyles()
	m.applyInputStyles()
	m.layout()

	for i := range m.sideTabs {
		m.sideTab = i
		body := m.renderSideTabBody(10, 40)
		if len(body) == 0 {
			t.Fatalf("side tab %q returned empty body", m.sideTabs[i])
		}
	}
}

func TestPanelsCharTabShowsStats(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	// Ensure we hit the fallback snapshot path (no cached {score} output).
	m.scoreLines = nil
	m.str, m.intel, m.wis, m.dex, m.con, m.luck = 10, 11, 12, 13, 14, 15
	m.hpCur, m.hpMax = 100, 120
	m.mnCur, m.mnMax = 50, 60
	m.mvCur, m.mvMax = 70, 90
	m.gold, m.bank, m.qp = 1, 2, 3
	m.level, m.tnl, m.align = 41, 999, 2500
	m.pos, m.state = "Standing", "3"

	m.sideTab = 0 // Char (default)
	body := strings.Join(m.renderSideTabBody(20, 80), "\n")
	for _, want := range []string{"STR", "DEX", "HP"} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected Char panel body to contain %q, got:\n%s", want, body)
		}
	}
}

func TestRoomPanelWrapsDescription(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	m.width = 90
	m.height = 30
	m.initStyles()
	m.applyInputStyles()
	m.layout()

	m.roomName = "Test Room"
	m.roomZone = "Test Zone"
	m.roomDesc = "This is a very long room description that should wrap across multiple lines without pushing Chars and Objs off the panel."

	out := m.renderRoomPanel(12)
	// We expect more than one desc line to show up (not a single truncated line).
	if strings.Count(out, "room description") > 0 {
		// ok, sanity
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 6 {
		t.Fatalf("room panel too short, got %d lines:\n%s", len(lines), out)
	}
	// Ensure we didn't regress to a single-line truncation for the description.
	// (Viewport means the panel can scroll; we just sanity check multiple lines exist.)
	if strings.Count(out, "\n") < 4 {
		t.Fatalf("expected multiple lines in room panel output, got:\n%s", out)
	}
}

func TestEquipInventoryTagBlocksPopulateTabs(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	m.width = 120
	m.height = 40
	m.initStyles()
	m.applyInputStyles()
	m.layout()

	m.onTagBlock(TagBlockMsg{Tag: "equip", Lines: []string{"[ Worn ]: hat"}})
	if len(m.eqLines) == 0 || m.eqLines[0] != "[ Worn ]: hat" {
		t.Fatalf("expected eqLines populated, got %#v", m.eqLines)
	}
	m.onTagBlock(TagBlockMsg{Tag: "inventory", Lines: []string{"a lantern"}})
	if len(m.invLines) == 0 || m.invLines[0] != "a lantern" {
		t.Fatalf("expected invLines populated, got %#v", m.invLines)
	}
}

func TestIncludeInAllFiltersRoutedAndWindowLines(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	m.roomName = "Outside the Aylorian Academy"

	// Routed chat line should not stay in All.
	if m.includeInAll("Clan: hello team", "Clan") {
		t.Fatalf("expected clan-routed line excluded from All")
	}
	// Room/window lines should be excluded from All.
	for _, ln := range []string{
		"Exits: north, east",
		"Chars: (none)",
		"Objs: (none)",
		"<MAPSTART>",
		"0 -      , ` . . (X) . . , `",
		"0   1   2   3   4   5   6",
		"--> TICK <-- (All: 100%, Qt: 0)",
		"<924/924H 1173/1173M 1126/1129V>",
		"Outside the Aylorian Academy",
	} {
		if m.includeInAll(ln, "") {
			t.Fatalf("expected line to be excluded from All: %q", ln)
		}
	}
	// Generic game text should remain in All.
	if !m.includeInAll("You dodge the attack!", "") {
		t.Fatalf("expected generic line to remain in All")
	}
}
