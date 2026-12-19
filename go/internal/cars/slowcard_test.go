package cars

import (
	"sync/atomic"
	"testing"
	"time"
)

// gatedKV is a card that takes until the gate opens, or three seconds, to
// take a write.
type gatedKV struct {
	*memKV
	gate  chan struct{}
	saves atomic.Int32
}

func (k *gatedKV) SaveConfig(key, value string) error {
	k.saves.Add(1)
	select {
	case <-k.gate:
	case <-time.After(3 * time.Second):
	}
	return k.memKV.SaveConfig(key, value)
}

// The control tick runs the fuse guard and the driver watchdog. A slow card
// may take seconds to store the cars' record; the tick goes on without it,
// and the write lands later.
func TestTickDoesNotWaitForASlowCard(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	card := &gatedKV{memKV: h.kv, gate: make(chan struct{})}
	h.rt.mu.Lock()
	h.rt.deps.Store = card
	h.rt.mu.Unlock()

	began := time.Now()
	h.plug("easee", "s1")
	if took := time.Since(began); took > time.Second {
		t.Fatalf("the tick waited %v for the card", took)
	}
	if card.saves.Load() == 0 {
		t.Fatal("the plug-in was not saved")
	}
	close(card.gate)
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.rt.mu.Lock()
		saving := h.rt.saving
		h.rt.mu.Unlock()
		if !saving {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if raw, ok := h.kv.LoadConfig(StoreKey); !ok || raw == "" {
		t.Fatal("nothing stored")
	}
}

// A write that lands after a newer save does not undo it.
func TestALateWriteKeepsTheNewerRecord(t *testing.T) {
	h := newHarness(t, homeConfig(), nil, nil)
	h.start()
	if err := h.rt.write(h.rt.snapshots+2, []byte(`"newer"`)); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.write(h.rt.snapshots+1, []byte(`"older"`)); err != nil {
		t.Fatal(err)
	}
	if raw, _ := h.kv.LoadConfig(StoreKey); raw != `"newer"` {
		t.Fatalf("stored %s", raw)
	}
}
