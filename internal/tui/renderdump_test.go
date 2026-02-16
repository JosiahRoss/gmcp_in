package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestRenderDumpMain(t *testing.T) {
	m := NewModel(ModelConfig{Addr: "test", AutoConnect: false})
	m.width = 80
	m.height = 24
	m.initStyles()
	m.applyInputStyles()
	m.layout()

	v := m.View()
	if !strings.Contains(v, "CHATS") {
		t.Fatalf("expected CHATS in view, got:\n%s", v)
	}
	if strings.Contains(v, "CHARACTER") {
		t.Fatalf("did not expect a standalone CHARACTER pane; use PANELS->Char tab instead. View:\n%s", v)
	}
	// Status header line is on the bottom now.
	lines0 := strings.Split(v, "\n")
	if len(lines0) == 0 || !strings.Contains(lines0[len(lines0)-1], "Aardwolf") {
		t.Fatalf("expected bottom status line to contain 'Aardwolf', got:\n%s", v)
	}
	maxW := 0
	var worst string
	for _, ln := range strings.Split(v, "\n") {
		w := lipgloss.Width(ln)
		if w > maxW {
			maxW = w
			worst = ln
		}
	}
	if maxW > 80 {
		t.Fatalf("view line too wide: max=%d worst=%q\n%s", maxW, worst, v)
	}

	lines := strings.Split(v, "\n")
	if len(lines) > 24 {
		t.Fatalf("view too tall: lines=%d (height=%d)\n%s", len(lines), 24, v)
	}
}
