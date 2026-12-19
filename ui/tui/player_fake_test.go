package tui

import (
	"slices"
	"sync"
	"time"

	"github.com/dlcuy22/molo"
	"github.com/dlcuy22/molo/dsp"
	"github.com/dlcuy22/molo/meta"
)

// fakePlayer is a molo.Player that never touches audio or the file system.
// It lets the model's key handling, event translation and rendering be driven
// from a unit test with no terminal and no engine.
type fakePlayer struct {
	mu       sync.Mutex
	snap     molo.Snapshot
	events   chan molo.Event
	queue    []string
	calls    []string
	tap      *fakeTap
	settings molo.Settings
	// applyErr makes the next ApplySettings fail, which is how a test drives
	// the picker's rejection path without a real engine.
	applyErr error
	closed   bool
}

func newFakePlayer() *fakePlayer {
	return &fakePlayer{
		events: make(chan molo.Event, 64),
		snap:   molo.Snapshot{Volume: 1, QueueIndex: -1},
		tap:    &fakeTap{},
	}
}

func (f *fakePlayer) record(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakePlayer) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, c := range f.calls {
		if c == call {
			return true
		}
	}

	return false
}

func (f *fakePlayer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.calls)
}

// callCountOf counts one command rather than all of them, which is what a test
// about how often a seek happens needs to assert.
func (f *fakePlayer) callCountOf(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}

	return n
}

func (f *fakePlayer) Snapshot() molo.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.snap
}

func (f *fakePlayer) Events() <-chan molo.Event { return f.events }

func (f *fakePlayer) DebugEvents() <-chan molo.DebugEvent { return nil }

func (f *fakePlayer) DebugDropped() int64 { return 0 }

func (f *fakePlayer) emit(ev molo.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.events <- ev
}

func (f *fakePlayer) Play(path string) error { return f.PlayQueue([]string{path}) }

func (f *fakePlayer) PlayQueue(paths []string) error {
	f.mu.Lock()
	f.record("PlayQueue")
	f.queue = append([]string(nil), paths...)
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Next() error {
	f.mu.Lock()
	f.record("Next")
	f.advanceLocked(1)
	f.mu.Unlock()

	return nil
}

// PlayIndex jumps within the fake's queue, recording the call so a test can
// assert a row click reached the engine as a jump rather than a rebuild.
func (f *fakePlayer) PlayIndex(index int) error {
	f.mu.Lock()
	f.record("PlayIndex")
	if index < 0 || index >= len(f.queue) {
		f.mu.Unlock()

		return molo.ErrIndexOutOfRange
	}
	f.snap.QueueIndex = index - 1
	f.advanceLocked(1)
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Prev() error {
	f.mu.Lock()
	f.record("Prev")
	f.advanceLocked(-1)
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) SetShuffle(on bool) error { return nil }

func (f *fakePlayer) Shuffled() bool { return false }

// advanceLocked moves the fake's current track within its queue so a next/prev
// in a test produces the track change and state a real engine would.
func (f *fakePlayer) advanceLocked(delta int) {
	if len(f.queue) == 0 {
		return
	}

	idx := f.snap.QueueIndex
	if idx < 0 {
		idx = 0
	} else {
		idx += delta
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(f.queue) {
		idx = len(f.queue) - 1
	}

	f.snap.QueueIndex = idx
	f.snap.QueueLen = len(f.queue)
	f.snap.Path = f.queue[idx]
	f.snap.Position = 0
	f.snap.Duration = 0
	f.snap.Meta = meta.Meta{}
	f.events <- molo.TrackChanged{Index: idx, Path: f.queue[idx]}
}

func (f *fakePlayer) Queue() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.queue...)
}

// Providers satisfies the facade. The TUI has no source chooser, so the
// local-only default is the whole list.
func (f *fakePlayer) Providers() []string { return nil }

// InsertQueue splices refs into the fake queue. The TUI does not use it, but
// the facade exposes it, so the fake has to satisfy the interface.
func (f *fakePlayer) InsertQueue(index int, refs []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("InsertQueue")

	at := index
	if at < 0 || at > len(f.queue) {
		at = len(f.queue)
	}
	next := make([]string, 0, len(f.queue)+len(refs))
	next = append(next, f.queue[:at]...)
	next = append(next, refs...)
	next = append(next, f.queue[at:]...)
	f.queue = next
	f.snap.QueueLen = len(next)

	return nil
}

// InsertQueueAndPlay satisfies the facade. The TUI does not use it.
func (f *fakePlayer) InsertQueueAndPlay(index int, refs []string) error {
	return f.InsertQueue(index, refs)
}

func (f *fakePlayer) MoveQueue(from, to int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if from < 0 || to < 0 || from >= len(f.queue) || to >= len(f.queue) {
		return molo.ErrIndexOutOfRange
	}
	ref := f.queue[from]
	f.queue = append(f.queue[:from], f.queue[from+1:]...)
	f.queue = append(f.queue[:to], append([]string{ref}, f.queue[to:]...)...)

	return nil
}

func (f *fakePlayer) MoveQueueIndices(indices []int, to int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(indices) == 0 {
		return molo.ErrIndexOutOfRange
	}
	sel := make(map[int]bool, len(indices))
	sorted := append([]int(nil), indices...)
	slices.Sort(sorted)
	var moved, rest []string
	for _, idx := range sorted {
		if idx < 0 || idx >= len(f.queue) {
			return molo.ErrIndexOutOfRange
		}
		if !sel[idx] {
			sel[idx] = true
			moved = append(moved, f.queue[idx])
		}
	}
	if to < 0 || to > len(f.queue)-len(moved) {
		return molo.ErrIndexOutOfRange
	}
	for i, r := range f.queue {
		if !sel[i] {
			rest = append(rest, r)
		}
	}
	f.queue = append(append(append([]string(nil), rest[:to]...), moved...), rest[to:]...)

	return nil
}

func (f *fakePlayer) RemoveQueue(index int) error {
	return f.RemoveQueueIndices([]int{index})
}

func (f *fakePlayer) RemoveQueueIndices(indices []int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(indices) == 0 {
		return molo.ErrIndexOutOfRange
	}
	sel := make(map[int]bool, len(indices))
	for _, idx := range indices {
		if idx < 0 || idx >= len(f.queue) {
			return molo.ErrIndexOutOfRange
		}
		sel[idx] = true
	}
	next := make([]string, 0, len(f.queue))
	for i, r := range f.queue {
		if !sel[i] {
			next = append(next, r)
		}
	}
	f.queue = next

	return nil
}

func (f *fakePlayer) ClearQueue() error {
	f.mu.Lock()
	f.record("ClearQueue")
	f.queue = nil
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Pause() error {
	f.mu.Lock()
	f.record("Pause")
	f.snap.State = molo.Paused
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Resume() error {
	f.mu.Lock()
	f.record("Resume")
	f.snap.State = molo.Playing
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Stop() error {
	f.mu.Lock()
	f.record("Stop")
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) Seek(d time.Duration) error {
	f.mu.Lock()
	f.record("Seek")
	f.snap.Position = d
	f.mu.Unlock()

	return nil
}

func (f *fakePlayer) SetVolume(v float64) {
	f.mu.Lock()
	f.record("SetVolume")
	f.snap.Volume = v
	f.mu.Unlock()
}

func (f *fakePlayer) Tap() molo.Tap { return f.tap }

func (f *fakePlayer) SwapDecoder(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SwapDecoder")
	f.settings.Decoder = name

	return nil
}

func (f *fakePlayer) SwapBackend(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SwapBackend")
	f.settings.Backend = name

	return nil
}

func (f *fakePlayer) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	close(f.events)

	return nil
}

func (f *fakePlayer) setSnapshot(fn func(*molo.Snapshot)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.snap)
}

// fakeTap serves canned mono frames. Read is non-blocking by contract; this one
// is too. Like the real tap it consumes what it returns, so a reader that drains
// the feed sees each frame exactly once and a second read with nothing left
// reports zero — the distinction the meter relies on.
type fakeTap struct {
	mu      sync.Mutex
	samples []float32
	read    int
	reads   int
}

func (t *fakeTap) Read(dst []float32) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reads++
	if t.read >= len(t.samples) {
		return 0
	}
	n := copy(dst, t.samples[t.read:])
	t.read += n

	return n
}

func (t *fakeTap) setSamples(s []float32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.samples = append([]float32(nil), s...)
	t.read = 0
}

func (t *fakeTap) readCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.reads
}

// Settings and ApplySettings satisfy the facade so the TUI fake stays a valid
// Player. The picker is the caller: the fake stores no state on a rejected
// update, mirroring the engine's all-or-nothing contract.
func (f *fakePlayer) Settings() molo.Settings {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.settings
}

func (f *fakePlayer) ApplySettings(s molo.Settings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ApplySettings")
	if f.applyErr != nil {
		return f.applyErr
	}
	f.settings = s

	return nil
}

// Crossfade and SetCrossfade satisfy the facade. The TUI does not drive the
// overlap yet, so the fake keeps no state for it.
func (f *fakePlayer) Crossfade() molo.CrossfadeSettings {
	return molo.CrossfadeSettings{}
}

func (f *fakePlayer) SetCrossfade(c molo.CrossfadeSettings) error {
	f.record("SetCrossfade")

	return nil
}

// Repeat and SetRepeat satisfy the facade. The TUI does not drive repeat yet,
// so the fake keeps no state for it.
func (f *fakePlayer) Repeat() molo.RepeatMode { return molo.RepeatOff }

func (f *fakePlayer) SetRepeat(m molo.RepeatMode) error {
	f.record("SetRepeat")

	return nil
}

// Pipeline, ApplyPipeline, EffectSchema and EffectKinds satisfy the facade's
// effect surface. The model does not drive them yet, so they keep just enough
// state for a test that checks the fake stays a valid Player.
func (f *fakePlayer) Pipeline() dsp.Pipeline {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.settings.Pipeline
}

func (f *fakePlayer) ApplyPipeline(p dsp.Pipeline) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ApplyPipeline")
	f.settings.Pipeline = p

	return nil
}

func (f *fakePlayer) EffectSchema(kind string) ([]dsp.Param, error) {
	return dsp.Default.Schema(kind)
}

func (f *fakePlayer) EffectKinds() []string { return dsp.Default.Kinds() }

// Effects satisfies the editor surface the Player interface embeds. The model
// does not drive the editor yet, so these are inert and change no state.
func (f *fakePlayer) Effects() molo.Effects                          { return f }
func (f *fakePlayer) EffectKindList() []molo.EffectKind              { return nil }
func (f *fakePlayer) EffectChain() molo.EffectChain                  { return molo.EffectChain{} }
func (f *fakePlayer) EffectMeters() []molo.EffectMeters              { return nil }
func (f *fakePlayer) AddEffect(kind, impl string) (string, error)    { return "", nil }
func (f *fakePlayer) RemoveEffect(id string) error                   { return nil }
func (f *fakePlayer) MoveEffect(id string, to int) error             { return nil }
func (f *fakePlayer) SetEffectParam(id, key string, value any) error { return nil }
func (f *fakePlayer) SetEffectBypass(id string, bypassed bool) error { return nil }

var _ molo.Player = (*fakePlayer)(nil)
