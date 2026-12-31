package rex

import (
	"strings"
	"testing"
	"time"
)

func (f *fake) count(suffix string) (n int) {
	for _, c := range f.calls {
		if strings.HasSuffix(c, suffix) {
			n++
		}
	}
	return n
}

// 只读快照与逐次查询给出相同答案，但整个过程每个 session 只列举一次。
func TestReadOnlySnapshot(t *testing.T) {
	ask := func(r Runtime) (out [4]bool) {
		_, b1 := r.Pane("B1")
		_, b9 := r.Pane("B9")
		return [4]bool{b1, b9, r.PaneGone("B1"), r.PaneGone("B9")}
	}
	for _, failing := range []bool{false, true} {
		var want, got [4]bool
		for _, snapshot := range []bool{false, true} {
			f := newFake()
			if failing {
				delete(f.resp, "api call -s S1 session.list_blocks")
			}
			r := f.rt(nil)
			if snapshot {
				r = r.ReadOnlySnapshot()
				got = ask(r)
				ask(r)
				// B1 仍在列举里，PaneGone 会另查一次；其余查找复用同一份列举。
				if n := f.count("session.list_blocks"); n != 2+2*2 {
					t.Errorf("failing=%v: list_blocks %d", failing, n)
				}
				continue
			}
			want = ask(r)
		}
		if got != want || got != [4]bool{true, false, false, !failing} {
			t.Errorf("failing=%v: snapshot %v, fresh %v", failing, got, want)
		}
	}

	f := newFake()
	r := f.rt(nil).ReadOnlySnapshot()
	for range 3 {
		r.Pane("B1")
		r.Pane("B0")
		r.PaneGone("B9")
	}
	if f.count("session.list") != 1 || f.count("session.list_blocks") != 2 {
		t.Errorf("one listing per run: %v", f.calls)
	}
	// 列举之后关闭的 block：仍在缓存里，回答“是否已关闭”前重新查。
	f.resp["api call -s S2 session.list_blocks"] = `{"blocks":[]}`
	if !r.PaneGone("B1") {
		t.Error("a block closed after the listing must be reported gone")
	}
}

// 列举开始之后写过的状态让列举作废；更早写下的沿用。
func TestExpireListing(t *testing.T) {
	f := newFake()
	r := f.rt(nil).ReadOnlySnapshot()
	r.ExpireListing(time.Now()) // 还没列举：无事可做
	r.Pane("B1")
	r.ExpireListing(time.Now().Add(-time.Minute))
	r.Pane("B1")
	if n := f.count("session.list"); n != 1 {
		t.Fatalf("旧状态沿用列举：%d", n)
	}
	r.ExpireListing(time.Now())
	r.Pane("B1")
	if n := f.count("session.list"); n != 2 {
		t.Fatalf("新状态须重列：%d", n)
	}
}

// 共用别的副本做的列举时：没找到且没列全，本副本也记为列举失败；找到了的不受影响。
func TestSharedListingFailureReachesEveryCopy(t *testing.T) {
	f := newFake()
	delete(f.resp, "api call -s S1 session.list_blocks")
	shared := f.rt(nil).ReadOnlySnapshot()
	shared.Blocks()
	found, foundFailed := shared.TrackListing()
	found.Pane("B1")
	if foundFailed() {
		t.Error("a team found in the listing is not affected")
	}
	missing, missingFailed := shared.TrackListing()
	missing.Pane("B0")
	if !missingFailed() {
		t.Error("an unfound block in an incomplete shared listing must report the failure")
	}
	if n := f.count("session.list"); n != 1 {
		t.Errorf("one listing: %d", n)
	}
}
