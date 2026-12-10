package costs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// File is one transcript read incrementally, holding what agent_costs.py's
// transcript_usage gathers in its loop: each message ID in first-seen order
// with its model, merged usage, visible characters, the characters that
// followed it, and whether it thought. The zero value is ready to use; a
// File is not safe for concurrent use.
type File struct {
	offset   int64       // just past the last line consumed
	info     os.FileInfo // the file the offset belongs to; nil before the first read
	messages []*message
	byKey    map[string]*message
	last     *message // the request the next tool results belong to
	// figures is the last Figures result, for the prices whose id is
	// figuresFor; nil once a line is consumed or the state reset.
	figures    *FileFigures
	figuresFor uint64
}

// message is one assistant message ID's state.
type message struct {
	model    string
	usage    map[string]usageValue // top-level usage, each integer at its largest
	creation *[2]int64             // the first record's cache_creation object's 5m and 1h counts, nil without one
	us       bool                  // inference_geo "us" on the first record
	visible  int64
	results  int64
	thinking bool
	at       time.Time // the first record's timestamp, zero when it has none
}

// usageValue is one top-level usage value: Python's int, float or anything else.
type usageValue struct {
	kind valueKind
	i    int64
	f    float64
}

type valueKind uint8

const (
	otherValue valueKind = iota
	intValue
	floatValue
)

// Update reads what path's file appended since the last call. A file
// smaller than the offset, or no longer the same file, is read again from
// the start with the state reset. A last line without its newline is read
// only when it is a whole JSON object.
func (f *File) Update(path string) error {
	fh, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("costs: read %s: %w", path, err)
	}
	defer fh.Close()
	info, err := fh.Stat()
	if err != nil {
		return fmt.Errorf("costs: read %s: %w", path, err)
	}
	if f.info == nil || !os.SameFile(f.info, info) || info.Size() < f.offset {
		*f = File{}
	}
	f.info = info
	defer func(start int64) {
		if f.offset != start {
			f.figures = nil
		}
	}(f.offset)
	if f.byKey == nil {
		f.byKey = map[string]*message{}
	}
	br := bufio.NewReaderSize(io.NewSectionReader(fh, f.offset, info.Size()-f.offset), 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if err == nil {
			f.record(line[:len(line)-1])
			f.offset += int64(len(line))
			continue
		}
		if !errors.Is(err, io.EOF) {
			return fmt.Errorf("costs: read %s: %w", path, err)
		}
		// A whole object without its newline is read at once, so a record
		// whose newline is late is counted now, as the script, reading to
		// the end of the file, would count it. Where the two differ: if the
		// line later continues (more bytes before its newline), the script
		// reads the joined line, which no longer parses, and counts nothing,
		// while this has already counted the object. Claude writes each
		// record with its newline, so a line never continues.
		if len(line) > 0 && wholeObject(line) {
			f.record(line)
			f.offset += int64(len(line))
		}
		return nil
	}
}

// wholeObject reports whether line is one complete JSON object, as a
// trailing piece must be to be read before its newline arrives.
func wholeObject(line []byte) bool {
	t := bytes.TrimLeft(pyDecodeReplace(line), " \t\r\n")
	return len(t) > 0 && t[0] == '{' && json.Valid(t)
}

// record is one pass of transcript_usage's loop over a line.
func (f *File) record(line []byte) {
	line = pyDecodeReplace(line)
	if t := bytes.TrimLeft(line, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		return // json.loads fails, or the record isn't a dict
	}
	var rec map[string]json.RawMessage
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	msg, ok := object(rec["message"])
	if !ok {
		if typ, _ := str(rec["type"]); typ == "attachment" && f.last != nil {
			f.last.results += attachmentChars(rec["attachment"])
		}
		return
	}
	role, _ := str(msg["role"])
	if role == "user" {
		if f.last != nil {
			f.last.results += userChars(msg["content"])
		}
		return
	}
	if role != "assistant" {
		return
	}
	usage, ok := object(msg["usage"])
	model, _ := str(msg["model"])
	if model == "" {
		model = "?"
	}
	if !ok || model == "<synthetic>" {
		f.last = nil
		return
	}
	key, _ := str(msg["id"])
	if key == "" {
		key, _ = str(rec["uuid"])
	}
	if key == "" {
		key = strconv.Itoa(len(f.messages))
	}
	m, seen := f.byKey[key]
	if !seen {
		m = newMessage(model, usage, rec["timestamp"])
		f.byKey[key] = m
		f.messages = append(f.messages, m)
	}
	f.last = m
	m.visible += visibleChars(msg["content"])
	if hasThinking(msg["content"]) {
		m.thinking = true
	}
	if !seen {
		return
	}
	for k, raw := range usage {
		v := parseUsageValue(raw)
		if v.kind != intValue {
			continue
		}
		kept, ok := m.usage[k]
		var larger bool
		switch {
		case !ok:
			larger = v.i > 0
		case kept.kind == intValue:
			larger = v.i > kept.i
		case kept.kind == floatValue:
			larger = float64(v.i) > kept.f
		}
		if larger {
			m.usage[k] = v
		}
	}
}

func newMessage(model string, usage map[string]json.RawMessage, timestamp json.RawMessage) *message {
	m := &message{model: model, usage: make(map[string]usageValue, len(usage))}
	for k, raw := range usage {
		m.usage[k] = parseUsageValue(raw)
	}
	if creation, ok := object(usage["cache_creation"]); ok {
		m.creation = &[2]int64{
			parseUsageValue(creation["ephemeral_5m_input_tokens"]).count(),
			parseUsageValue(creation["ephemeral_1h_input_tokens"]).count(),
		}
	}
	geo, _ := str(usage["inference_geo"])
	m.us = geo == "us"
	if s, ok := str(timestamp); ok {
		if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
			m.at = at
		}
	}
	return m
}

// parseUsageValue classifies a JSON value as Python's json.loads types it:
// an int only for an integer literal.
func parseUsageValue(raw json.RawMessage) usageValue {
	s := string(bytes.TrimSpace(raw))
	if s == "" || !(s[0] == '-' || s[0] >= '0' && s[0] <= '9') {
		return usageValue{}
	}
	if !strings.ContainsAny(s, ".eE") {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return usageValue{kind: intValue, i: i}
		}
		return usageValue{}
	}
	if fl, err := strconv.ParseFloat(s, 64); err == nil {
		return usageValue{kind: floatValue, f: fl}
	}
	return usageValue{}
}

// count is request_usage's count: the value when it is an int, else 0.
func (v usageValue) count() int64 {
	if v.kind == intValue {
		return v.i
	}
	return 0
}

func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	return m, json.Unmarshal(t, &m) == nil
}

func array(raw json.RawMessage) ([]json.RawMessage, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '[' {
		return nil, false
	}
	var a []json.RawMessage
	return a, json.Unmarshal(t, &a) == nil
}

func str(raw json.RawMessage) (string, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '"' {
		return "", false
	}
	var s string
	return s, json.Unmarshal(t, &s) == nil
}

// strLen is len(x or "") for a value that is a string or falsy: the
// string's code points, else 0.
func strLen(raw json.RawMessage) int64 {
	s, _ := str(raw)
	return pyLen(s)
}

// blocks is a content list's dict elements, nil when content is no list.
func blocks(content json.RawMessage) []map[string]json.RawMessage {
	items, ok := array(content)
	if !ok {
		return nil
	}
	var out []map[string]json.RawMessage
	for _, item := range items {
		if b, ok := object(item); ok {
			out = append(out, b)
		}
	}
	return out
}

func blockType(b map[string]json.RawMessage) string {
	t, _ := str(b["type"])
	return t
}

// hasThinking is has_thinking.
func hasThinking(content json.RawMessage) bool {
	for _, b := range blocks(content) {
		if t := blockType(b); t == "thinking" || t == "redacted_thinking" {
			return true
		}
	}
	return false
}

// visibleChars is visible_chars: text, visible thinking and tool input.
func visibleChars(content json.RawMessage) int64 {
	var n int64
	for _, b := range blocks(content) {
		switch blockType(b) {
		case "text":
			n += strLen(b["text"])
		case "thinking":
			n += strLen(b["thinking"])
		case "tool_use":
			if input := b["input"]; !pyFalsy(input) {
				n += pyDumpsLen(input)
			} else {
				n += 2 // json.dumps({})
			}
		}
	}
	return n
}

// resultChars is result_chars: the tool_result blocks' text.
func resultChars(content json.RawMessage) int64 {
	var n int64
	for _, b := range blocks(content) {
		if blockType(b) != "tool_result" {
			continue
		}
		body := b["content"]
		if s, ok := str(body); ok {
			n += pyLen(s)
			continue
		}
		for _, part := range blocks(body) {
			if blockType(part) == "text" {
				n += strLen(part["text"])
			}
		}
	}
	return n
}

// userChars is user_chars: a string, or the text and tool_result blocks.
func userChars(content json.RawMessage) int64 {
	if s, ok := str(content); ok {
		return pyLen(s)
	}
	var n int64
	for _, b := range blocks(content) {
		if blockType(b) == "text" {
			n += strLen(b["text"])
		}
	}
	return n + resultChars(content)
}

// attachmentTextKeys is ATTACHMENT_TEXT_KEYS.
var attachmentTextKeys = map[string]bool{"text": true, "content": true, "prompt": true, "snippet": true}

// attachmentSkippedTypes is ATTACHMENT_SKIPPED_TYPES.
var attachmentSkippedTypes = map[string]bool{"prompt_snapshot": true, "deferred_tools_record": true}

// attachmentChars is attachment_chars.
func attachmentChars(raw json.RawMessage) int64 {
	att, ok := object(raw)
	if !ok {
		return 0
	}
	typ, _ := str(att["type"])
	if attachmentSkippedTypes[typ] {
		return 0
	}
	if strings.HasSuffix(typ, "_delta") {
		return pyObjectLen(att, func(k string) bool {
			return strings.HasSuffix(k, "Names") || strings.HasSuffix(k, "Types")
		})
	}
	return textChars(raw, false)
}

// textChars is _text_chars.
func textChars(raw json.RawMessage, counting bool) int64 {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return 0
	}
	switch t[0] {
	case '"':
		if !counting {
			return 0
		}
		return strLen(t)
	case '[':
		items, _ := array(t)
		var n int64
		for _, item := range items {
			n += textChars(item, counting)
		}
		return n
	case '{':
		obj, _ := object(t)
		var n int64
		for k, v := range obj {
			n += textChars(v, counting || attachmentTextKeys[k])
		}
		return n
	}
	return 0
}
