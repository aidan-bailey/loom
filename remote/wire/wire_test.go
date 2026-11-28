package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleFrames is one valid frame of every type, each with every field of
// its payload set to a value of its own.
func sampleFrames() []Frame {
	done := &Exit{Job: 7, Attempt: 2, Code: 3, Signal: "SIGTERM", MaxRSSKB: 2048, CPUSeconds: 1.5, WallSeconds: 2.5, Error: "boom"}
	return []Frame{
		{Type: TypeHello, Hello: &Hello{
			Build: "v1", Arch: "linux/amd64", CPUs: 8, MemBytes: 8192, DiskFreeBytes: 4096,
			Heads: []RepoHead{{Repo: "loom-260b68d9", Commit: "abc"}},
			Held:  &Held{Job: 7, Attempt: 2, Offset: 4096, Done: done},
		}},
		{Type: TypeState, State: &State{State: StateIdle, Reason: "ready"}},
		{Type: TypeAccepted, Accepted: &JobRef{Job: 7, Attempt: 2}},
		{Type: TypeStarted, Started: &JobRef{Job: 7, Attempt: 2}},
		{Type: TypeRefused, Refused: &Refused{Job: 7, Attempt: 2, Reason: "no disk"}},
		{Type: TypeChunk, Chunk: &Chunk{Job: 7, Attempt: 2, Offset: 10, Data: []byte("hi")}},
		{Type: TypeExit, Exit: done},
		{Type: TypeLeaving, Leaving: &Reason{Reason: "idle"}},
		{Type: TypeWelcome, Welcome: &Welcome{Worker: "w-1a2b3c4d", IdleTimeoutSecs: 900, MaxAgeSecs: 14400, JobCapSecs: 5400}},
		{Type: TypeOffer, Offer: &Offer{
			Job: 7, Attempt: 2, Repo: "loom-260b68d9", Commit: "abc", Folder: "sched",
			Argv: []string{"cargo", "test"}, Env: []string{"RUST_LOG=debug"}, Bundle: true,
		}},
		{Type: TypeAck, Ack: &Ack{Job: 7, Attempt: 2, Offset: 10, Exit: true}},
		{Type: TypeCancel, Cancel: &JobRef{Job: 7, Attempt: 2}},
		{Type: TypeDrain, Drain: &Reason{Reason: "the daemon was upgraded"}},
	}
}

// withPayloadOf is f carrying g's payload as well as its own.
func withPayloadOf(f, g Frame) Frame {
	fv, gv := reflect.ValueOf(&f).Elem(), reflect.ValueOf(g)
	for i := range gv.NumField() {
		if gv.Field(i).Kind() == reflect.Pointer && !gv.Field(i).IsNil() {
			fv.Field(i).Set(gv.Field(i))
		}
	}
	return f
}

// TestFrame_JSONShape pins every key the wire carries, and the keys it
// leaves out: a renamed or retagged field changes what a peer of another
// build reads.
func TestFrame_JSONShape(t *testing.T) {
	hello := func(mutate func(*Hello)) Frame {
		h := &Hello{Build: "v1", Arch: "linux/amd64", CPUs: 8, MemBytes: 8192, DiskFreeBytes: 4096}
		mutate(h)
		return Frame{Type: TypeHello, Hello: h}
	}
	tests := []struct {
		name  string
		frame Frame
		want  string
	}{
		{"a bare hello", hello(func(*Hello) {}),
			`{"type":"hello","hello":{"build":"v1","arch":"linux/amd64","cpus":8,"mem_bytes":8192,"disk_free_bytes":4096}}`},
		{"a hello holding a job still running", hello(func(h *Hello) { h.Held = &Held{Job: 7, Attempt: 2, Offset: 4096} }),
			`{"type":"hello","hello":{"build":"v1","arch":"linux/amd64","cpus":8,"mem_bytes":8192,"disk_free_bytes":4096,"held":{"job":7,"attempt":2,"offset":4096}}}`},
		{"a hello with heads and a finished job", hello(func(h *Hello) {
			h.Heads = []RepoHead{{Repo: "loom-260b68d9", Commit: "abc"}}
			h.Held = &Held{Job: 7, Attempt: 2, Offset: 4096, Done: &Exit{Job: 7, Attempt: 2, Code: 3, Signal: "SIGTERM", MaxRSSKB: 2048, CPUSeconds: 1.5, WallSeconds: 2.5, Error: "boom"}}
		}),
			`{"type":"hello","hello":{"build":"v1","arch":"linux/amd64","cpus":8,"mem_bytes":8192,"disk_free_bytes":4096,"heads":[{"repo":"loom-260b68d9","commit":"abc"}],"held":{"job":7,"attempt":2,"offset":4096,"done":{"job":7,"attempt":2,"code":3,"signal":"SIGTERM","max_rss_kb":2048,"cpu_seconds":1.5,"wall_seconds":2.5,"error":"boom"}}}}`},
		{"a state", Frame{Type: TypeState, State: &State{State: StateIdle, Reason: "ready"}},
			`{"type":"state","state":{"state":"idle","reason":"ready"}}`},
		{"an accepted", Frame{Type: TypeAccepted, Accepted: &JobRef{Job: 7, Attempt: 2}},
			`{"type":"accepted","accepted":{"job":7,"attempt":2}}`},
		{"a started", Frame{Type: TypeStarted, Started: &JobRef{Job: 7, Attempt: 2}},
			`{"type":"started","started":{"job":7,"attempt":2}}`},
		{"a refused", Frame{Type: TypeRefused, Refused: &Refused{Job: 7, Attempt: 2, Reason: "no disk"}},
			`{"type":"refused","refused":{"job":7,"attempt":2,"reason":"no disk"}}`},
		{"a chunk, its data in base64", Frame{Type: TypeChunk, Chunk: &Chunk{Job: 7, Attempt: 2, Offset: 10, Data: []byte("hi")}},
			`{"type":"chunk","chunk":{"job":7,"attempt":2,"offset":10,"data":"aGk="}}`},
		{"an exit with no signal or error", Frame{Type: TypeExit, Exit: &Exit{Job: 7, Attempt: 2, Code: 3, MaxRSSKB: 2048, CPUSeconds: 1.5, WallSeconds: 2.5}},
			`{"type":"exit","exit":{"job":7,"attempt":2,"code":3,"max_rss_kb":2048,"cpu_seconds":1.5,"wall_seconds":2.5}}`},
		{"a leaving", Frame{Type: TypeLeaving, Leaving: &Reason{Reason: "idle"}},
			`{"type":"leaving","leaving":{"reason":"idle"}}`},
		{"a welcome", Frame{Type: TypeWelcome, Welcome: &Welcome{Worker: "w-1a2b3c4d", IdleTimeoutSecs: 900, MaxAgeSecs: 14400, JobCapSecs: 5400}},
			`{"type":"welcome","welcome":{"worker":"w-1a2b3c4d","idle_timeout_secs":900,"max_age_secs":14400,"job_cap_secs":5400}}`},
		{"an offer", Frame{Type: TypeOffer, Offer: &Offer{Job: 7, Attempt: 2, Repo: "loom-260b68d9", Commit: "abc", Folder: "sched", Argv: []string{"cargo", "test"}, Env: []string{"RUST_LOG=debug"}, Bundle: true}},
			`{"type":"offer","offer":{"job":7,"attempt":2,"repo":"loom-260b68d9","commit":"abc","folder":"sched","argv":["cargo","test"],"env":["RUST_LOG=debug"],"bundle":true}}`},
		{"an ack", Frame{Type: TypeAck, Ack: &Ack{Job: 7, Attempt: 2, Offset: 10}},
			`{"type":"ack","ack":{"job":7,"attempt":2,"offset":10}}`},
		{"an ack that settled the exit", Frame{Type: TypeAck, Ack: &Ack{Job: 7, Attempt: 2, Offset: 10, Exit: true}},
			`{"type":"ack","ack":{"job":7,"attempt":2,"offset":10,"exit":true}}`},
		{"a cancel", Frame{Type: TypeCancel, Cancel: &JobRef{Job: 7, Attempt: 2}},
			`{"type":"cancel","cancel":{"job":7,"attempt":2}}`},
		{"a drain", Frame{Type: TypeDrain, Drain: &Reason{Reason: "the daemon was upgraded"}},
			`{"type":"drain","drain":{"reason":"the daemon was upgraded"}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.frame.Validate(), "a shape row is a valid frame")
			got, err := json.Marshal(tc.frame)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
		})
	}
}

func TestJoinBodies_JSONShape(t *testing.T) {
	got, err := json.Marshal(JoinRequest{Token: "t", Build: "v1", Arch: "linux/amd64"})
	require.NoError(t, err)
	assert.Equal(t, `{"token":"t","build":"v1","arch":"linux/amd64"}`, string(got))
	got, err = json.Marshal(JoinResponse{Worker: "w-1", Credential: "c"})
	require.NoError(t, err)
	assert.Equal(t, `{"worker":"w-1","credential":"c"}`, string(got))
}

func TestFrame_Validate(t *testing.T) {
	for _, f := range sampleFrames() {
		assert.NoError(t, f.Validate(), "a valid %s frame", f.Type)
	}
	chunk := func(n int) Frame {
		return Frame{Type: TypeChunk, Chunk: &Chunk{Job: 1, Data: make([]byte, n)}}
	}
	tests := []struct {
		name  string
		frame Frame
		want  string // the error text; "" for none
	}{
		{"no type", Frame{}, `frame: unknown type ""`},
		{"an unknown type", Frame{Type: "ping"}, `frame: unknown type "ping"`},
		{"a hello with no payload", Frame{Type: TypeHello}, `frame: type "hello" needs its hello payload`},
		{"a chunk of no bytes", chunk(0), ""},
		{"a chunk of MaxChunk bytes", chunk(MaxChunk), ""},
		{"a chunk of MaxChunk and a byte", chunk(MaxChunk + 1), `frame: type "chunk" carries 262145 bytes: at most 262144`},
		{"zero attempts and offsets", Frame{Type: TypeAck, Ack: &Ack{}}, ""},
		{"a negative held attempt", Frame{Type: TypeHello, Hello: &Hello{Held: &Held{Attempt: -1}}}, `frame: type "hello": held attempt is -1: it can't be negative`},
		{"a negative held offset", Frame{Type: TypeHello, Hello: &Hello{Held: &Held{Offset: -2}}}, `frame: type "hello": held offset is -2: it can't be negative`},
		{"a negative held exit attempt", Frame{Type: TypeHello, Hello: &Hello{Held: &Held{Done: &Exit{Attempt: -3}}}}, `frame: type "hello": held exit attempt is -3: it can't be negative`},
		{"a negative accepted attempt", Frame{Type: TypeAccepted, Accepted: &JobRef{Attempt: -1}}, `frame: type "accepted": attempt is -1: it can't be negative`},
		{"a negative started attempt", Frame{Type: TypeStarted, Started: &JobRef{Attempt: -1}}, `frame: type "started": attempt is -1: it can't be negative`},
		{"a negative cancel attempt", Frame{Type: TypeCancel, Cancel: &JobRef{Attempt: -1}}, `frame: type "cancel": attempt is -1: it can't be negative`},
		{"a negative refused attempt", Frame{Type: TypeRefused, Refused: &Refused{Attempt: -1}}, `frame: type "refused": attempt is -1: it can't be negative`},
		{"a negative exit attempt", Frame{Type: TypeExit, Exit: &Exit{Attempt: -1}}, `frame: type "exit": attempt is -1: it can't be negative`},
		{"a negative offer attempt", Frame{Type: TypeOffer, Offer: &Offer{Attempt: -1}}, `frame: type "offer": attempt is -1: it can't be negative`},
		{"a negative ack attempt", Frame{Type: TypeAck, Ack: &Ack{Attempt: -1}}, `frame: type "ack": attempt is -1: it can't be negative`},
		{"a negative ack offset", Frame{Type: TypeAck, Ack: &Ack{Offset: -1}}, `frame: type "ack": offset is -1: it can't be negative`},
		{"a negative chunk attempt", Frame{Type: TypeChunk, Chunk: &Chunk{Attempt: -1}}, `frame: type "chunk": attempt is -1: it can't be negative`},
		{"a negative chunk offset", Frame{Type: TypeChunk, Chunk: &Chunk{Offset: -1}}, `frame: type "chunk": offset is -1: it can't be negative`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.frame.Validate()
			if tc.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.want)
		})
	}
}

// TestFrame_ValidateTheTypeNamesThePayload: every type needs its own
// payload, whichever other payload the frame carries.
func TestFrame_ValidateTheTypeNamesThePayload(t *testing.T) {
	for _, f := range sampleFrames() {
		for _, g := range sampleFrames() {
			if f.Type == g.Type {
				continue
			}
			h := f
			h.Type = g.Type
			assert.EqualError(t, h.Validate(), fmt.Sprintf("frame: type %q needs its %s payload", g.Type, g.Type), "a %s payload under type %s", f.Type, g.Type)
		}
	}
}

// TestFrame_ValidateRefusesTwoPayloads: a frame carries the payload of its
// type and no other, whichever other it is.
func TestFrame_ValidateRefusesTwoPayloads(t *testing.T) {
	for _, f := range sampleFrames() {
		for _, g := range sampleFrames() {
			if f.Type == g.Type {
				continue
			}
			assert.EqualError(t, withPayloadOf(f, g).Validate(), fmt.Sprintf("frame: type %q also carries a %s payload", f.Type, g.Type))
		}
	}
}

// foreignImports is the imports of the Go source src that are not the
// standard library's: a standard path has no dot in its first element.
func foreignImports(src string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
			out = append(out, path)
		}
	}
	return out, nil
}

func TestForeignImports_Detection(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{"no imports", "package p\n", nil},
		{"one standard import", "package p\nimport \"fmt\"\n", nil},
		{"standard imports with a slash", "package p\nimport (\n\t\"encoding/json\"\n\t\"net/http\"\n)\n", nil},
		{"a loom package", "package p\nimport \"github.com/aidan-bailey/loom/sched\"\n", []string{"github.com/aidan-bailey/loom/sched"}},
		{"another module", "package p\nimport \"golang.org/x/sys/unix\"\n", []string{"golang.org/x/sys/unix"}},
		{"a mix", "package p\nimport (\n\t\"fmt\"\n\t\"github.com/stretchr/testify/assert\"\n\t\"io\"\n)\n", []string{"github.com/stretchr/testify/assert"}},
		{"an aliased import", "package p\nimport x \"github.com/aidan-bailey/loom/core\"\n", []string{"github.com/aidan-bailey/loom/core"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := foreignImports(tc.src)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestWire_ImportsOnlyTheStandardLibrary: the worker and the daemon both
// build this package, so it takes nothing of loom's.
func TestWire_ImportsOnlyTheStandardLibrary(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		foreign, err := foreignImports(string(src))
		require.NoError(t, err)
		assert.Empty(t, foreign, "%s imports outside the standard library", name)
		checked++
	}
	assert.NotZero(t, checked, "no source file was checked")
}

// TestFrame_EncodeDecodeRoundTrips: every type survives the wire with every
// field it carries.
func TestFrame_EncodeDecodeRoundTrips(t *testing.T) {
	for _, f := range sampleFrames() {
		t.Run(f.Type, func(t *testing.T) {
			b, err := Encode(f)
			require.NoError(t, err)
			got, err := Decode(b)
			require.NoError(t, err)
			assert.Equal(t, f, got)
		})
	}
}

func TestEncode_RefusesAnInvalidFrame(t *testing.T) {
	_, err := Encode(Frame{})
	assert.EqualError(t, err, `frame: unknown type ""`)
	_, err = Encode(Frame{Type: TypeChunk, Chunk: &Chunk{Offset: -1}})
	assert.ErrorContains(t, err, "can't be negative")
}

// TestEncode_TheLimitIsMaxFrame: an Offer whose JSON is exactly MaxFrame
// bytes encodes and decodes, and one byte more is refused.
func TestEncode_TheLimitIsMaxFrame(t *testing.T) {
	offer := func(n int) Frame {
		return Frame{Type: TypeOffer, Offer: &Offer{Job: 7, Argv: []string{strings.Repeat("a", n)}}}
	}
	base, err := Encode(offer(0))
	require.NoError(t, err)
	fits := MaxFrame - len(base)

	b, err := Encode(offer(fits))
	require.NoError(t, err)
	assert.Len(t, b, MaxFrame)
	got, err := Decode(b)
	require.NoError(t, err)
	assert.Equal(t, offer(fits), got)

	_, err = Encode(offer(fits + 1))
	assert.EqualError(t, err, "frame: the encoded frame is 1048577 bytes: at most 1048576")
}

// TestEncode_AMaxChunkFits: the largest chunk the daemon accepts, in base64
// with its envelope, is inside MaxFrame.
func TestEncode_AMaxChunkFits(t *testing.T) {
	data := bytes.Repeat([]byte{0xfe, 0x01, 0x7f}, MaxChunk/3+1)[:MaxChunk]
	f := Frame{Type: TypeChunk, Chunk: &Chunk{Job: 7, Attempt: 2, Offset: 1 << 40, Data: data}}
	b, err := Encode(f)
	require.NoError(t, err)
	assert.Less(t, len(b), MaxFrame)
	got, err := Decode(b)
	require.NoError(t, err)
	assert.Equal(t, f, got)
}

func TestDecode_RefusesWhatIsNotAValidFrame(t *testing.T) {
	const cancel = `{"type":"cancel","cancel":{"job":1,"attempt":0}}`
	tests := []struct {
		name string
		in   string
		want string // a part of the error
	}{
		{"an unknown type with a payload", `{"type":"ping","ping":{"job":1}}`, `unknown type "ping"`},
		{"a second frame after the first", cancel + `{"type":"drain","drain":{"reason":"x"}}`, "unexpected data after the frame"},
		{"junk after the frame", cancel + " x", "unexpected data after the frame"},
		{"a stray brace after the frame", cancel + "}", "unexpected data after the frame"},
		{"no payload for the type", `{"type":"hello"}`, `type "hello" needs its hello payload`},
		{"an empty object", `{}`, `unknown type ""`},
		{"null", `null`, `unknown type ""`},
		{"an array", `[]`, ""},
		{"not JSON", `nope`, ""},
		{"nothing", ``, ""},
		{"a payload of the wrong shape", `{"type":"cancel","cancel":"x"}`, ""},
		{"data that is not base64", `{"type":"chunk","chunk":{"job":1,"attempt":0,"offset":0,"data":"***"}}`, ""},
		{"a negative attempt", `{"type":"cancel","cancel":{"job":1,"attempt":-1}}`, "can't be negative"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode([]byte(tc.in))
			require.Error(t, err)
			assert.True(t, strings.HasPrefix(err.Error(), "frame: "), err.Error())
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// TestDecode_IgnoresAFieldItDoesNotKnow: a newer daemon's frame carries fields
// this build lacks, at the top level and inside a payload, and still decodes
// to the frame it knows, so an older worker reads it.
func TestDecode_IgnoresAFieldItDoesNotKnow(t *testing.T) {
	want := Frame{Type: TypeCancel, Cancel: &JobRef{Job: 1}}
	for name, in := range map[string]string{
		"a top-level field": `{"type":"cancel","cancel":{"job":1,"attempt":0},"extra":1}`,
		"a nested field":    `{"type":"cancel","cancel":{"job":1,"attempt":0,"why":"x"}}`,
		"a nested object":   `{"type":"cancel","cancel":{"job":1,"attempt":0},"later":{"a":[1,2,{"b":null}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Decode([]byte(in))
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestDecode_AcceptsWhiteSpaceAroundTheFrame(t *testing.T) {
	got, err := Decode([]byte("  \n{\"type\":\"cancel\",\"cancel\":{\"job\":1,\"attempt\":0}}\r\n\t "))
	require.NoError(t, err)
	assert.Equal(t, Frame{Type: TypeCancel, Cancel: &JobRef{Job: 1}}, got)
}

// TestDecode_TheLimitIsMaxFrame: a frame of exactly MaxFrame bytes decodes, a
// byte more is refused, and a payload that is not JSON at all is refused for
// its size before it is parsed.
func TestDecode_TheLimitIsMaxFrame(t *testing.T) {
	const valid = `{"type":"cancel","cancel":{"job":1,"attempt":0}}`
	padded := func(n int) []byte { return []byte(valid + strings.Repeat(" ", n-len(valid))) }

	_, err := Decode(padded(MaxFrame))
	assert.NoError(t, err, "MaxFrame bytes")

	_, err = Decode(padded(MaxFrame + 1))
	assert.EqualError(t, err, "frame: the payload is 1048577 bytes: at most 1048576")

	_, err = Decode(bytes.Repeat([]byte("x"), MaxFrame+1))
	assert.EqualError(t, err, "frame: the payload is 1048577 bytes: at most 1048576", "the size comes before the parse")
}
