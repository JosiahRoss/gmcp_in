package tui

import (
	"fmt"
	"time"
)

type ConnectMsg struct {
	Addr    string
	Timeout time.Duration
}

type ConnectedMsg struct {
	Addr string
}

type DisconnectedMsg struct {
	Err error
}

func (m DisconnectedMsg) ErrorString() string {
	if m.Err == nil {
		return "disconnected"
	}
	return fmt.Sprintf("disconnected: %v", m.Err)
}

type LineMsg struct {
	Line string
}

type GMCPMsg struct {
	Module string
	Raw    string
	JSON   any
}

// GMCPEnabledMsg indicates telnet negotiation has enabled GMCP.
// This is sent from the network read loop and handled on the Bubble Tea UI goroutine.
type GMCPEnabledMsg struct{}

type TagMsg struct {
	Tag     string
	Payload string
	RawLine string
}

type TagBlockMsg struct {
	Tag   string
	Lines []string
	Raw   string
}

type ErrMsg struct {
	Err error
}

// UITickMsg is a 1Hz UI timer used for countdown indicators.
type UITickMsg struct{}
