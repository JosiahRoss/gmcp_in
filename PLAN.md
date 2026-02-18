# Plan: Finish the Aardwolf Go Client

## Current State Summary

The client has solid working infrastructure: telnet/GMCP parsing, SQLite storage, a
multi-pane Bubble Tea TUI, chat filtering, and the full network/I/O pipeline. What
remains are five concrete gaps that prevent it from being considered "done".

---

## Gap 1 — go.mod toolchain version blocks all builds and tests

**File**: `go.mod`

**Problem**: The module declares `go 1.25.0` but only Go 1.24.7 is installed.
Every `go build` and `go test` attempt fails with:
```
go: go.mod requires go >= 1.25.0 (running go 1.24.7; GOTOOLCHAIN=local)
```

**Fix**: Lower the `go` directive from `1.25.0` to `1.24` in `go.mod`.
This is a one-line change and is the prerequisite for everything else.

---

## Gap 2 — Room exits are never populated from GMCP

**File**: `internal/tui/model.go` — `applyRoomInfo()`

**Problem**: `renderExitsLine()` shows `"[ Exits: - ]"` indefinitely because
`applyRoomInfo()` never reads the `exits` field from the `room.info` GMCP payload.
The field `m.roomExits` exists; the store key `"room.exits"` exists; but nothing
ever writes to them from live data.

**Fix**: In `applyRoomInfo()`, after the existing name/zone/desc handling, add:
```go
// Exits as a plain string (e.g. "n s e w")
if s, _ := obj["exits"].(string); s != "" {
    m.roomExits = s
    if m.cfg.Store != nil {
        m.cfg.Store.SetState("char", "room.exits", s)
    }
}
// Exits as a direction-keyed map (e.g. {"n":{"room":1234}, "s":...})
if em, ok := obj["exits"].(map[string]any); ok {
    dirs := make([]string, 0, len(em))
    for dir := range em {
        dirs = append(dirs, dir)
    }
    sort.Strings(dirs)
    s := strings.Join(dirs, " ")
    m.roomExits = s
    if m.cfg.Store != nil {
        m.cfg.Store.SetState("char", "room.exits", s)
    }
}
```

---

## Gap 3 — {stats} tag fields never applied to live vitals

**Files**: `internal/aardwolf/stats_tag.go`, `internal/tui/model.go`

**Problem**: Aardwolf sends `{stats}` on every tick as the primary fallback for
HP/mana/moves when GMCP is unavailable or lagging. `ParseStatsPayload()` splits
the comma-separated values but doesn't assign meaning to positions. `onTag()` stores
the raw payload but never updates `m.hpCur`, `m.hpMax`, etc.

The Aardwolf `{stats}` positional format is:
```
{stats}hp,maxhp,mana,maxmana,moves,maxmoves,tnl,level,align,hitroll,damroll,wimpy,...
```
(positions 0–7 are reliably hp/maxhp/mana/maxmana/moves/maxmoves/tnl/level)

**Fix (two parts)**:

1. In `stats_tag.go`, add a `StatsVitals` struct and extractor:
```go
type StatsVitals struct {
    HP, MaxHP, Mana, MaxMana, Moves, MaxMoves int
    TNL, Level                                int
    Valid                                     bool
}

func ExtractVitals(fields []string) StatsVitals {
    if len(fields) < 6 {
        return StatsVitals{}
    }
    v := StatsVitals{Valid: true}
    v.HP      = atoi(fields[0])
    v.MaxHP   = atoi(fields[1])
    v.Mana    = atoi(fields[2])
    v.MaxMana = atoi(fields[3])
    v.Moves   = atoi(fields[4])
    v.MaxMoves= atoi(fields[5])
    if len(fields) > 6 { v.TNL   = atoi(fields[6]) }
    if len(fields) > 7 { v.Level = atoi(fields[7]) }
    return v
}
```

2. In `model.go` `onTag()`, after `m.lastStatsTag = msg.Payload`:
```go
if vitals := aardwolf.ExtractVitals(fields); vitals.Valid {
    if vitals.HP    > 0 { m.hpCur = vitals.HP }
    if vitals.MaxHP > 0 { m.hpMax = vitals.MaxHP }
    // ... mana, moves, tnl, level similarly
}
```

---

## Gap 4 — Quest tab shows raw JSON

**File**: `internal/tui/model.go` — `renderSideTabBody()` case `"Qst"`

**Problem**: The Qst tab displays the full unparsed JSON string from `comm.quest`,
which is unreadable in the narrow panel. For example:
```
{"action":"ready","target":"a dire wolf","room":"Dark Forest","time":30}
```

**Fix**: Parse the stored JSON and render labelled fields:
```
Action : ready
Target : a dire wolf
Room   : Dark Forest
Time   : 30 min
```
Use `encoding/json.Unmarshal` into a `map[string]any`, then iterate over known keys
(`action`, `target`, `room`, `time`, `reward`, `qp`, `gold`) in display order.
Fall back to showing the raw string if parsing fails.

---

## Gap 5 — Group members collected but never displayed

**File**: `internal/tui/model.go`

**Problem**: `applyGroup()` logs each member's name + raw JSON to the store, but
there is no side panel tab to view it. Players in a group have no in-UI visibility
of party status.

**Fix**:
1. Add `"Grp"` to `sideTabs` after `"Qst"`:
   ```go
   m.sideTabs = []string{"Char", "EQ", "Inv", "Qst", "Grp", "Notes", "GMCP"}
   ```
2. Add a `case "Grp":` branch in `renderSideTabBody()`:
   - Read `"group"/"raw"` from the store, unmarshal the JSON
   - If `members` array present, display each member's name + HP/mana if available
   - Fall back to `"(solo)"` if empty or store unavailable

---

## Gap 6 — Tests: add coverage for the new code

**Files**: `internal/aardwolf/stats_tag_test.go` (new), `internal/tui/panels_test.go`
(extend)

- Test `ExtractVitals()` with full and partial field slices
- Test that `renderSideTabBody("Qst")` formats known JSON keys correctly
- Test that `renderSideTabBody("Grp")` shows `"(solo)"` when empty

---

## Execution Order

1. Fix `go.mod` — enables building and running tests immediately
2. Gap 2: room exits in `applyRoomInfo()`
3. Gap 3: `{stats}` vitals extraction (stats_tag.go first, then model.go)
4. Gap 4: quest display formatting
5. Gap 5: Group tab
6. Gap 6: tests for the new code
7. Build, run `go test ./...`, commit and push to `claude/review-go-client-gbsLZ`
