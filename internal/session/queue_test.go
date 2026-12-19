package session

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dlcuy22/molo/decode"
	"github.com/dlcuy22/molo/playback"
)

// newQueueSession wires a session whose decoder opens a real fixture and whose
// device actually consumes, so end of track is reached by draining rather than
// by a timer.
func newQueueSession(t *testing.T) (*Session, *recorderFactory) {
	t.Helper()

	factory := &recorderFactory{build: func() playback.Device { return newPumpDevice(nil) }}
	cfg := testConfig()
	cfg.newDevice = factory.new
	s := newSession(t, cfg)

	return s, factory
}

func TestPlayStartsTheTrack(t *testing.T) {
	s, _ := newQueueSession(t)
	path := fixture(t, "short_stereo.opus")

	if err := s.Play(path); err != nil {
		t.Fatalf("Play: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	snap := s.Snapshot()
	if snap.Path != path {
		t.Fatalf("Snapshot.Path = %q, want %q", snap.Path, path)
	}
	if snap.QueueIndex != 0 || snap.QueueLen != 1 {
		t.Fatalf("queue = %d of %d, want 0 of 1", snap.QueueIndex, snap.QueueLen)
	}
	if snap.Format != canonicalFormat {
		t.Fatalf("Snapshot.Format = %+v, want %+v", snap.Format, canonicalFormat)
	}
	if ev := waitTrackChanged(t, s, 0, 2*time.Second); ev.Path != path {
		t.Fatalf("TrackChanged = %+v, want path %q", ev, path)
	}
}

func TestPlayQueueSetsTheWholeQueue(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.PlayQueue([]string{a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	got := s.Queue()
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("Queue() = %q, want [%q %q]", got, a, b)
	}
	if snap := s.Snapshot(); snap.QueueLen != 2 || snap.QueueIndex != 0 {
		t.Fatalf("queue = %d of %d, want 0 of 2", snap.QueueIndex, snap.QueueLen)
	}
}

func TestAutoAdvancesOnEndOfTrack(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.PlayQueue([]string{a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	// The first track ends and the second starts without any command.
	changed := waitTrackChanged(t, s, 1, 5*time.Second)
	if changed.Path != b {
		t.Fatalf("TrackChanged = %+v, want path %q", changed, b)
	}
	waitState(t, s, StateStopped, 5*time.Second)
	if got := s.Snapshot().QueueIndex; got != 1 {
		t.Fatalf("QueueIndex after the queue drains = %d, want 1", got)
	}
	if got := s.Snapshot().QueueLen; got != 2 {
		t.Fatalf("QueueLen = %d, want 2", got)
	}
}

func TestAutoAdvanceEmitsTrackEndedThenTrackChanged(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.PlayQueue([]string{a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}

	// Collect the tail of the event stream and check that the end of track 0
	// is reported before the start of track 1.
	sawEnded := false
	deadline := time.After(6 * time.Second)
	for {
		select {
		case ev := <-s.Events():
			switch ev := ev.(type) {
			case TrackEnded:
				sawEnded = true
			case TrackChanged:
				if ev.Index == 1 {
					if !sawEnded {
						t.Fatal("TrackChanged for the next track arrived before TrackEnded")
					}

					return
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for the track handoff")
		}
	}
}

func TestNextAndPrevMoveThroughTheQueue(t *testing.T) {
	cfg := testConfig()
	cfg.openDecoder = func(_, path string) (decode.Decoder, error) { return &toneDecoder{value: 0.5, total: 1 << 40}, nil }
	cfg.newDevice = (&recorderFactory{build: func() playback.Device { return newPumpDevice(nil) }}).new
	s := newSession(t, cfg)

	if err := s.PlayQueue([]string{"a", "b", "c"}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)
	if got := s.Snapshot().QueueIndex; got != 0 {
		t.Fatalf("QueueIndex = %d, want 0", got)
	}

	if err := s.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	eventually(t, 2*time.Second, "index 1", func() bool { return s.Snapshot().QueueIndex == 1 })

	if err := s.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	eventually(t, 2*time.Second, "index 2", func() bool { return s.Snapshot().QueueIndex == 2 })

	// Next past the last track stops rather than wrapping.
	if err := s.Next(); err != nil {
		t.Fatalf("Next past the end: %v", err)
	}
	waitState(t, s, StateStopped, 2*time.Second)
	if got := s.Snapshot().QueueIndex; got != 2 {
		t.Fatalf("QueueIndex after stop = %d, want the last index 2", got)
	}

	// Prev from Stopped starts the previous track.
	if err := s.Prev(); err != nil {
		t.Fatalf("Prev: %v", err)
	}
	waitState(t, s, StatePlaying, 2*time.Second)
	eventually(t, 2*time.Second, "index 1", func() bool { return s.Snapshot().QueueIndex == 1 })
}

func TestEmptyQueueCommandsAreRejected(t *testing.T) {
	s, _ := newQueueSession(t)

	if err := s.Play(""); !errors.Is(err, ErrEmptyPath) {
		t.Fatalf("Play(\"\") = %v, want ErrEmptyPath", err)
	}
	if err := s.PlayQueue(nil); !errors.Is(err, ErrEmptyQueue) {
		t.Fatalf("PlayQueue(nil) = %v, want ErrEmptyQueue", err)
	}
	if err := s.PlayQueue([]string{}); !errors.Is(err, ErrEmptyQueue) {
		t.Fatalf("PlayQueue(empty) = %v, want ErrEmptyQueue", err)
	}
	if err := s.Seek(-time.Second); !errors.Is(err, ErrNegativeSeek) {
		t.Fatalf("Seek(negative) = %v, want ErrNegativeSeek", err)
	}
}

func TestNextAndPrevOnAnEmptyQueueAreInert(t *testing.T) {
	s, _ := newQueueSession(t)

	if err := s.Next(); err != nil {
		t.Fatalf("Next on an empty queue: %v", err)
	}
	if err := s.Prev(); err != nil {
		t.Fatalf("Prev on an empty queue: %v", err)
	}
	if got := s.Snapshot().State; got != StateIdle {
		t.Fatalf("state = %s, want Idle", stateName(got))
	}
}

// TestInsertQueueKeepsTheCurrentTrackPlaying is the whole point of insertion:
// the track that is sounding must not be interrupted, and the inserted ref must
// be what the engine reaches next.
func TestInsertQueueKeepsTheCurrentTrackPlaying(t *testing.T) {
	s, factory := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	// Insert at the current index + 1, which is what "play next" means.
	if err := s.InsertQueue(1, []string{c}); err != nil {
		t.Fatalf("InsertQueue: %v", err)
	}

	// The insert is asynchronous like every command, so wait for the queue it
	// produced rather than reading immediately.
	eventually(t, 2*time.Second, "queue length 3", func() bool {
		return s.Snapshot().QueueLen == 3
	})

	if got := s.Queue(); len(got) != 3 || got[0] != a || got[1] != c || got[2] != b {
		t.Fatalf("Queue() = %q, want [%q %q %q]", got, a, c, b)
	}

	// The current track did not move and is still sounding. A re-seat would
	// have opened a second device; an uninterrupted track opens exactly one.
	snap := s.Snapshot()
	if snap.Path != a || snap.QueueIndex != 0 || snap.State != StatePlaying {
		t.Fatalf("after insert: path=%q index=%d state=%s, want the same track still playing", snap.Path, snap.QueueIndex, stateName(snap.State))
	}
	if factory.count() != 1 {
		t.Fatalf("devices built = %d, want 1: the insert must not rebuild the track", factory.count())
	}

	// Advancing now reaches the inserted track, which is what "play next" was
	// asking for.
	if err := s.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if changed := waitTrackChanged(t, s, 1, 3*time.Second); changed.Path != c {
		t.Fatalf("TrackChanged = %+v, want the inserted ref %q", changed, c)
	}
}

// TestInsertQueueAppendsWhenNoTrackIsLive pins the fallback: with nothing
// playing there is no "next", so the refs join the end.
func TestInsertQueueAppendsWhenNoTrackIsLive(t *testing.T) {
	s, _ := newQueueSession(t)

	if err := s.InsertQueue(0, []string{"ytm:a"}); err != nil {
		t.Fatalf("InsertQueue on an empty session: %v", err)
	}
	if err := s.InsertQueue(5, []string{"ytm:b"}); err != nil {
		t.Fatalf("InsertQueue past the end: %v", err)
	}
	eventually(t, 2*time.Second, "queue length 2", func() bool {
		return s.Snapshot().QueueLen == 2
	})

	if got := s.Queue(); len(got) != 2 || got[0] != "ytm:a" || got[1] != "ytm:b" {
		t.Fatalf("Queue() = %q, want [ytm:a ytm:b]", got)
	}
	// Nothing started: an insert is not a play.
	if got := s.Snapshot().State; got != StateIdle {
		t.Fatalf("state = %s, want Idle", stateName(got))
	}
}

// TestInsertQueueRejectsBadInput pins the synchronous validation, so a caller
// gets an immediate error rather than a silent no-op.
func TestInsertQueueRejectsBadInput(t *testing.T) {
	s, _ := newQueueSession(t)

	if err := s.InsertQueue(0, nil); !errors.Is(err, ErrEmptyQueue) {
		t.Fatalf("InsertQueue(nil) = %v, want ErrEmptyQueue", err)
	}
	if err := s.InsertQueue(0, []string{""}); !errors.Is(err, ErrEmptyPath) {
		t.Fatalf("InsertQueue(empty ref) = %v, want ErrEmptyPath", err)
	}
}

// TestInsertQueueAndPlayStartsWhenIdle is the "play now" path: with nothing
// live the insert also starts the track, in one command.
func TestInsertQueueAndPlayStartsWhenIdle(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.InsertQueueAndPlay(0, []string{a}); err != nil {
		t.Fatalf("InsertQueueAndPlay: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)
	if snap := s.Snapshot(); snap.Path != a || snap.QueueIndex != 0 || snap.QueueLen != 1 {
		t.Fatalf("snapshot = %+v, want %q at 0 of 1", snap, a)
	}

	// A second ref joins the queue after it, and playing it would cut off the
	// live track, so it is refused rather than interrupting.
	if err := s.InsertQueueAndPlay(1, []string{b}); !errors.Is(err, ErrNoLiveTrack) {
		t.Fatalf("InsertQueueAndPlay over a live track = %v, want ErrNoLiveTrack", err)
	}
	if snap := s.Snapshot(); snap.Path != a || snap.QueueLen != 1 {
		t.Fatalf("a refused insert changed state: %+v", snap)
	}
}

// TestInsertQueueAndPlayDegradesWhenATrackStartedLate pins the control-loop
// re-check: the refusal on the caller's goroutine is only a fast path, and the
// decision is remade where the queue is owned, so a track that started in
// between must not be cut off.
func TestInsertQueueAndPlayDegradesWhenATrackStartedLate(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.PlayQueue([]string{a}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	// Enqueue the command directly, bypassing the caller-side refusal, to model
	// the race where liveness changed after the check. The control loop must
	// degrade it to a plain insert.
	s.enqueue(command{kind: cmdInsertQueue, index: 1, paths: []string{b}, play: true})
	eventually(t, 2*time.Second, "queue length 2", func() bool {
		return s.Snapshot().QueueLen == 2
	})

	snap := s.Snapshot()
	if snap.Path != a || snap.QueueIndex != 0 || snap.State != StatePlaying {
		t.Fatalf("a late insert cut the track off: %+v", snap)
	}
	if got := s.Queue(); len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("Queue() = %q, want [%q %q]", got, a, b)
	}
}

// TestInsertQueueBeforeTheCurrentTrackAppends guards the ownership rule: the
// engine cannot re-seat a live streamer, so an insert that would move the
// current track is an append rather than a silent corruption of "next".
func TestInsertQueueBeforeTheCurrentTrackAppends(t *testing.T) {
	cfg := testConfig()
	cfg.openDecoder = func(_, path string) (decode.Decoder, error) {
		return &toneDecoder{value: 0.5, total: 1 << 40}, nil
	}
	cfg.newDevice = (&recorderFactory{build: func() playback.Device { return newPumpDevice(nil) }}).new
	s := newSession(t, cfg)

	if err := s.PlayQueue([]string{"a", "b"}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)
	if err := s.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	eventually(t, 3*time.Second, "second track live", func() bool {
		return s.Snapshot().QueueIndex == 1
	})

	if err := s.InsertQueue(0, []string{"x"}); err != nil {
		t.Fatalf("InsertQueue: %v", err)
	}
	eventually(t, 2*time.Second, "queue length 3", func() bool {
		return s.Snapshot().QueueLen == 3
	})

	got := s.Queue()
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "x" {
		t.Fatalf("Queue() = %q, want [a b x]: an insert before the current track must append", got)
	}
	if snap := s.Snapshot(); snap.QueueIndex != 1 || snap.Path != "b" {
		t.Fatalf("current track moved: index=%d path=%q, want 1 and %q", snap.QueueIndex, snap.Path, "b")
	}
}

// TestShuffleBakesAnOrderAndRestoresIt pins the two halves of baked shuffle:
// turning it on permutes the queue once and keeps the playing track at the
// head, and turning it off restores the original order. Nothing here restarts
// the track, so the device count stays at one.
func TestShuffleBakesAnOrderAndRestoresIt(t *testing.T) {
	s, factory := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b, c}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	s.shuffleSeedOverride = 1
	if err := s.SetShuffle(true); err != nil {
		t.Fatalf("SetShuffle(true): %v", err)
	}
	eventually(t, 2*time.Second, "shuffle on", func() bool { return s.Shuffled() })

	shuffled := s.Queue()
	if len(shuffled) != 3 {
		t.Fatalf("Queue() length after shuffle = %d, want 3", len(shuffled))
	}
	// The playing track is always first, so the queue continues from here.
	if shuffled[0] != a {
		t.Fatalf("shuffled queue head = %q, want the playing track %q", shuffled[0], a)
	}
	if !sameSet(shuffled, []string{a, b, c}) {
		t.Fatalf("shuffled queue %q is not a permutation of [a b c]", shuffled)
	}
	if snap := s.Snapshot(); snap.Path != a || snap.State != StatePlaying {
		t.Fatalf("shuffle restarted the track: path=%q state=%s", snap.Path, stateName(snap.State))
	}
	if factory.count() != 1 {
		t.Fatalf("devices built = %d, want 1: a shuffle must not reopen the track", factory.count())
	}

	if err := s.SetShuffle(false); err != nil {
		t.Fatalf("SetShuffle(false): %v", err)
	}
	eventually(t, 2*time.Second, "shuffle off", func() bool { return !s.Shuffled() })
	if got := s.Queue(); !reflect.DeepEqual(got, []string{a, b, c}) {
		t.Fatalf("Queue() after unshuffle = %q, want the original [a b c]", got)
	}
	if snap := s.Snapshot(); snap.Path != a || snap.QueueIndex != 0 {
		t.Fatalf("after unshuffle: path=%q index=%d, want %q at 0", snap.Path, snap.QueueIndex, a)
	}
}

// TestShuffleNextFollowsTheBakedOrder proves the baked semantics: Next walks
// the shuffled list in order rather than picking a random track per advance, so
// two runs over the same seed produce the same sequence.
func TestShuffleNextFollowsTheBakedOrder(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b, c, d := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus"), fixture(t, "sine_mono_48k.flac")

	if err := s.PlayQueue([]string{a, b, c, d}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	s.shuffleSeedOverride = 7
	if err := s.SetShuffle(true); err != nil {
		t.Fatalf("SetShuffle(true): %v", err)
	}
	eventually(t, 2*time.Second, "shuffle on", func() bool { return s.Shuffled() })

	want := s.Queue()
	if err := s.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	eventually(t, 3*time.Second, "second shuffled track", func() bool {
		return s.Snapshot().QueueIndex == 1
	})
	if got := s.Snapshot().Path; got != want[1] {
		t.Fatalf("after Next path = %q, want the baked second entry %q", got, want[1])
	}
}

// sameSet reports whether two ref lists hold the same multiset of refs.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		counts[s]--
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}

	return true
}

// TestMoveQueueKeepsThePlayingTrackByRef pins the reorder contract: the queue
// changes order, the live streamer is not reopened, and the index follows the
// track rather than staying on the slot.
func TestMoveQueueKeepsThePlayingTrackByRef(t *testing.T) {
	s, factory := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b, c}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)
	if factory.count() != 1 {
		t.Fatalf("devices built = %d, want 1", factory.count())
	}

	// Move the playing track to the end.
	if err := s.MoveQueue(0, 2); err != nil {
		t.Fatalf("MoveQueue: %v", err)
	}
	eventually(t, 2*time.Second, "queue reordered", func() bool {
		q := s.Queue()
		return len(q) == 3 && q[2] == a
	})
	if got := s.Queue(); got[0] != b || got[1] != c || got[2] != a {
		t.Fatalf("Queue() = %q, want [%q %q %q]", got, b, c, a)
	}
	snap := s.Snapshot()
	if snap.Path != a || snap.QueueIndex != 2 || snap.State != StatePlaying {
		t.Fatalf("after move: path=%q index=%d state=%s", snap.Path, snap.QueueIndex, stateName(snap.State))
	}
	if factory.count() != 1 {
		t.Fatalf("devices built = %d, want 1: a move must not reopen the track", factory.count())
	}

	// Moving another entry across the current one adjusts the index.
	if err := s.MoveQueue(0, 2); err != nil {
		t.Fatalf("MoveQueue: %v", err)
	}
	eventually(t, 2*time.Second, "index adjusted", func() bool {
		return s.Snapshot().Path == a && s.Snapshot().QueueIndex == 1
	})
}

func TestMoveQueueRejectsBadIndices(t *testing.T) {
	s, _ := newQueueSession(t)
	if err := s.InsertQueue(0, []string{"ytm:a", "ytm:b"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, "queue length 2", func() bool { return s.Snapshot().QueueLen == 2 })

	for _, pair := range [][2]int{{-1, 0}, {0, -1}, {2, 0}, {0, 2}} {
		if err := s.MoveQueue(pair[0], pair[1]); !errors.Is(err, ErrIndexOutOfRange) {
			t.Fatalf("MoveQueue(%d,%d) = %v, want ErrIndexOutOfRange", pair[0], pair[1], err)
		}
	}
}

func TestRemoveQueueAdjustsIndexAndAdvancesWhenActiveRemoved(t *testing.T) {
	s, factory := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b, c}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	if err := s.PlayIndex(1); err != nil {
		t.Fatalf("PlayIndex(1): %v", err)
	}
	eventually(t, 2*time.Second, "index 1 active", func() bool {
		return s.Snapshot().QueueIndex == 1 && s.Snapshot().Path == b
	})

	// Removing entry before active shifts index down without restarting playback.
	beforeCount := factory.count()
	if err := s.RemoveQueue(0); err != nil {
		t.Fatalf("RemoveQueue(0): %v", err)
	}
	eventually(t, 2*time.Second, "index adjusted to 0", func() bool {
		snap := s.Snapshot()
		return snap.QueueLen == 2 && snap.QueueIndex == 0 && snap.Path == b
	})
	if factory.count() != beforeCount {
		t.Fatalf("devices rebuilt on inactive remove: got %d, want %d", factory.count(), beforeCount)
	}

	// Removing active track advances into c seamlessly.
	if err := s.RemoveQueue(0); err != nil {
		t.Fatalf("RemoveQueue(active): %v", err)
	}
	eventually(t, 2*time.Second, "advanced to c", func() bool {
		snap := s.Snapshot()
		return snap.QueueLen == 1 && snap.QueueIndex == 0 && snap.Path == c
	})

	// Removing the sole remaining track clears playback to stopped with an empty queue.
	if err := s.RemoveQueue(0); err != nil {
		t.Fatalf("RemoveQueue(last): %v", err)
	}
	eventually(t, 2*time.Second, "cleared last track", func() bool {
		snap := s.Snapshot()
		return snap.State == StateStopped && snap.QueueLen == 0 && snap.QueueIndex == -1
	})
}

func TestClearQueueStopsAndEmptiesQueue(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus")

	if err := s.PlayQueue([]string{a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	if err := s.ClearQueue(); err != nil {
		t.Fatalf("ClearQueue: %v", err)
	}
	eventually(t, 2*time.Second, "queue cleared", func() bool {
		snap := s.Snapshot()
		return snap.State == StateStopped && snap.QueueLen == 0 && snap.QueueIndex == -1 && snap.Path == "" && len(s.Queue()) == 0
	})
}

func TestMoveQueueIndicesGathersGroupAndTracksPlayingSlot(t *testing.T) {
	s, factory := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b, c, a, b}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	if err := s.PlayIndex(2); err != nil {
		t.Fatalf("PlayIndex(2): %v", err)
	}
	eventually(t, 2*time.Second, "index 2 active", func() bool {
		return s.Snapshot().QueueIndex == 2 && s.Snapshot().Path == c
	})
	devicesBefore := factory.count()

	// Move non-contiguous [0, 3] before the final track (index 2 among remaining [b, c, b]).
	if err := s.MoveQueueIndices([]int{3, 0}, 2); err != nil {
		t.Fatalf("MoveQueueIndices: %v", err)
	}
	eventually(t, 2*time.Second, "group gathered at slot 2", func() bool {
		q := s.Queue()
		return len(q) == 5 && q[0] == b && q[1] == c && q[2] == a && q[3] == a && q[4] == b
	})
	snap := s.Snapshot()
	if snap.QueueIndex != 1 || snap.Path != c {
		t.Fatalf("after unselected group move: index=%d path=%q", snap.QueueIndex, snap.Path)
	}
	if factory.count() != devicesBefore {
		t.Fatalf("devices built = %d, want %d", factory.count(), devicesBefore)
	}

	// Move group [1, 3] (including playing c at 1) to end (slot 3 among remaining [b, a, b]).
	if err := s.MoveQueueIndices([]int{1, 3}, 3); err != nil {
		t.Fatalf("MoveQueueIndices active: %v", err)
	}
	eventually(t, 2*time.Second, "active group moved to end", func() bool {
		q := s.Queue()
		return len(q) == 5 && q[0] == b && q[1] == a && q[2] == b && q[3] == c && q[4] == a
	})
	snap = s.Snapshot()
	if snap.QueueIndex != 3 || snap.Path != c {
		t.Fatalf("after active group move: index=%d path=%q", snap.QueueIndex, snap.Path)
	}
	if factory.count() != devicesBefore {
		t.Fatalf("devices built = %d, want %d", factory.count(), devicesBefore)
	}

	for _, bad := range []struct {
		idx []int
		to  int
	}{
		{nil, 0},
		{[]int{-1}, 0},
		{[]int{5}, 0},
		{[]int{0, 2}, 4},
		{[]int{0, 2}, -1},
	} {
		if err := s.MoveQueueIndices(bad.idx, bad.to); !errors.Is(err, ErrIndexOutOfRange) {
			t.Fatalf("MoveQueueIndices(%v, %d) = %v, want ErrIndexOutOfRange", bad.idx, bad.to, err)
		}
	}
}

func TestRemoveQueueIndicesAtomicallyAdvancesOrStops(t *testing.T) {
	s, _ := newQueueSession(t)
	a, b, c := fixture(t, "short_stereo.opus"), fixture(t, "mono_1s.opus"), fixture(t, "stereo_2s.opus")

	if err := s.PlayQueue([]string{a, b, c, a}); err != nil {
		t.Fatalf("PlayQueue: %v", err)
	}
	waitState(t, s, StatePlaying, 3*time.Second)

	if err := s.PlayIndex(1); err != nil {
		t.Fatalf("PlayIndex(1): %v", err)
	}
	waitTrackChanged(t, s, 1, 2*time.Second)

	// Drain any earlier events before triggering atomic removal.
	for {
		select {
		case <-s.Events():
		default:
			goto drained
		}
	}
drained:
	// Remove active (1) and following track (2) in one call: skips opening track 2, opens slot 3 once.
	if err := s.RemoveQueueIndices([]int{2, 1}); err != nil {
		t.Fatalf("RemoveQueueIndices: %v", err)
	}
	tc := waitTrackChanged(t, s, 1, 2*time.Second)
	if tc.Path != a {
		t.Fatalf("TrackChanged after RemoveQueueIndices = %+v, want path %q (must skip intermediate track c)", tc, a)
	}
	eventually(t, 2*time.Second, "advanced directly past removed block", func() bool {
		snap := s.Snapshot()
		return snap.QueueLen == 2 && snap.QueueIndex == 1 && snap.Path == a
	})

	// Removing all remaining tracks clears queue cleanly.
	if err := s.RemoveQueueIndices([]int{0, 1}); err != nil {
		t.Fatalf("RemoveQueueIndices(all): %v", err)
	}
	eventually(t, 2*time.Second, "cleared after removing all", func() bool {
		snap := s.Snapshot()
		return snap.State == StateStopped && snap.QueueLen == 0 && snap.QueueIndex == -1
	})
}
