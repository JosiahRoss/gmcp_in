package aardwolf

import "strings"

type TagLine struct {
	Tag     string
	Payload string
	RawLine string
}

type TagBlock struct {
	Tag   string
	Lines []string
	Raw   string
}

// TagStream parses a stream of lines and emits tag line/block events.
// It understands "{tag}" ... "{/tag}" blocks (payload-less start tag).
type TagStream struct {
	blockTag   string
	blockEnd   string
	blockLines []string
	blockRaw   []string
}

// Feed consumes one line. It returns:
// - lineEv: a single-line tag event (for "{stats}..."), or nil
// - blockEv: a completed tag block event, or nil
// - passthrough: whether the line should be treated as normal output
func (ts *TagStream) Feed(line string) (lineEv *TagLine, blockEv *TagBlock, passthrough bool) {
	if ts.blockTag != "" {
		// Angle-bracket blocks (MAP) close with a literal terminator.
		if ts.blockEnd != "" && strings.EqualFold(strings.TrimSpace(line), ts.blockEnd) {
			ts.blockRaw = append(ts.blockRaw, line)
			b := &TagBlock{
				Tag:   ts.blockTag,
				Lines: append([]string(nil), ts.blockLines...),
				Raw:   strings.Join(ts.blockRaw, "\n"),
			}
			ts.blockTag = ""
			ts.blockEnd = ""
			ts.blockLines = ts.blockLines[:0]
			ts.blockRaw = ts.blockRaw[:0]
			return nil, b, false
		}
		// Curly-brace blocks close with "{/tag}".
		if tag, _, ok := ParseTagLine(line); ok && tag == "/"+ts.blockTag {
			ts.blockRaw = append(ts.blockRaw, line)
			b := &TagBlock{
				Tag:   ts.blockTag,
				Lines: append([]string(nil), ts.blockLines...),
				Raw:   strings.Join(ts.blockRaw, "\n"),
			}
			ts.blockTag = ""
			ts.blockEnd = ""
			ts.blockLines = ts.blockLines[:0]
			ts.blockRaw = ts.blockRaw[:0]
			return nil, b, false
		}
		ts.blockLines = append(ts.blockLines, line)
		ts.blockRaw = append(ts.blockRaw, line)
		return nil, nil, false
	}

	// Angle-bracket MAP blocks: <MAPSTART> ... <MAPEND>
	switch strings.ToUpper(strings.TrimSpace(line)) {
	case "<MAPSTART>":
		ts.blockTag = "map"
		ts.blockEnd = "<MAPEND>"
		ts.blockLines = make([]string, 0, 64)
		ts.blockRaw = make([]string, 0, 80)
		ts.blockRaw = append(ts.blockRaw, line)
		return nil, nil, false
	}

	tag, payload, ok := ParseTagLine(line)
	if !ok {
		return nil, nil, true
	}

	// Block start: "{tag}" with no payload, not a closing tag.
	if payload == "" && !strings.HasPrefix(tag, "/") {
		ts.blockTag = tag
		ts.blockEnd = ""
		ts.blockLines = make([]string, 0, 64)
		ts.blockRaw = make([]string, 0, 80)
		ts.blockRaw = append(ts.blockRaw, line)
		return nil, nil, false
	}

	return &TagLine{Tag: tag, Payload: payload, RawLine: line}, nil, false
}
