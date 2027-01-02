package main

import (
	"testing"
)

func TestPresetAndRuntimeErrors(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{"default_profile":{"owner":"cc","worker":"cc","advisor":"none","engine_map":{"cc":"cc"}}}`)
	has(t, e.mustFail("up", "--preset", "review"), "default_profile.advisor", "指明配置项")
	t.Setenv("NAKAMA_RUNTIME", "bogus")
	_, out, _ := e.runSplit("status", "--json", "--repo")
	eq(t, errorCodes(parseDoc(t, out)), "bad_runtime", "--repo")
}
