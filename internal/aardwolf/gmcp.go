package aardwolf

import "github.com/JosiahRoss/aardwolf-go-client/internal/gmcp"

// GMCPHandshakePayloads returns a standard GMCP handshake payload sequence for Aardwolf.
// These payloads do NOT include telnet IAC SB/SE framing.
func GMCPHandshakePayloads(clientName, version string) [][]byte {
	hello := map[string]any{
		"client":  clientName,
		"version": version,
	}

	// GMCP package strings are "package version".
	pkgs := []string{
		"core 1",
		"char 1",
		"char.base 1",
		"char.vitals 1",
		"char.worth 1",
		"char.stats 1",
		"char.status 1",
		"char.maxstats 1",
		"room 1",
		"room.info 1",
		"comm 1",
		"comm.channel 1",
		"comm.quest 1",
		"comm.tick 1",
		"group 1",
	}

	reqs := []string{
		"char",
		"vitals",
		"worth",
		"room",
		"area",
		"sectors",
		"group",
		"comm.quest",
		"comm.tick",
		"quest",
	}

	var out [][]byte
	out = append(out, gmcp.EncodeJSON("Core.Hello", hello))
	out = append(out, gmcp.EncodeJSON("Core.Supports.Set", pkgs))
	for _, r := range reqs {
		out = append(out, gmcp.Encode("request", r))
	}
	return out
}
