package rex

import (
	"strings"
	"testing"
)

func resolveFake(reply string, calls *[]string) Runtime {
	return Runtime{Exec: func(_ []byte, args ...string) ([]byte, int) {
		line := strings.Join(args[1:], " ")
		*calls = append(*calls, line)
		if strings.HasPrefix(line, "api call target.resolve ") {
			return []byte(reply), 0
		}
		return nil, 1
	}}
}

func TestLocateResolve(t *testing.T) {
	const b = "block:1"
	ok := `{"results":[{"query":"block:1","status":"resolved","target":{"kind":"block","session_id":"S","window_id":"W","block_id":"block:1"}}]}`
	for name, c := range map[string]struct {
		reply    string
		ok, gone bool
	}{
		"找到":        {ok, true, false},
		"确证不在":      {`{"results":[{"query":"block:1","status":"not_found"}]}`, false, true},
		"缺项":        {`{"results":[]}`, false, false},
		"歧义":        {`{"results":[{"query":"block:1","status":"ambiguous"}]}`, false, false},
		"同一项两次":     {`{"results":[{"query":"block:1","status":"not_found"},{"query":"block:1","status":"not_found"}]}`, false, false},
		"是 session": {`{"results":[{"query":"block:1","status":"resolved","target":{"kind":"session","session_id":"S","block_id":"block:1"}}]}`, false, false},
		"block 对不上": {`{"results":[{"query":"block:1","status":"resolved","target":{"kind":"block","session_id":"S","block_id":"block:2"}}]}`, false, false},
		"不是 JSON":   {`boom`, false, false},
	} {
		var calls []string
		r, failed := resolveFake(c.reply, &calls).TrackListing()
		_, found, gone := r.locate(b)
		if found != c.ok || gone != c.gone || failed() != (!c.ok && !c.gone) || len(calls) != 1 {
			t.Errorf("%s: ok=%v gone=%v failed=%v calls=%v", name, found, gone, failed(), calls)
		}
	}
}

func TestPrimeAndProgramStatesBatch(t *testing.T) {
	var calls []string
	r := resolveFake(`{"results":[{"query":"A","status":"resolved","target":{"kind":"block","session_id":"S","block_id":"A"}},{"query":"B","status":"not_found"}]}`, &calls)
	m := r.Memoized().ReadOnlySnapshot()
	m.Prime([]string{"A", "B"})
	if _, ok, _ := m.locate("A"); !ok {
		t.Fatal("A")
	}
	if _, _, gone := m.locate("B"); !gone || len(calls) != 1 {
		t.Fatalf("Prime 之后不应再查：%v", calls)
	}
	calls = nil
	r.ProgramStates([]string{"A", "B"})
	if n := strings.Count(strings.Join(calls, "\n"), "target.resolve"); n != 1 {
		t.Fatalf("定位应合成一次：%v", calls)
	}
}
