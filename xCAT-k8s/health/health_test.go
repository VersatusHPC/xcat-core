package health

import (
	"strings"
	"testing"
)

const nodesJSON = `{"items":[
 {"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"MemoryPressure","status":"False"},{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"w1"},"status":{"conditions":[{"type":"Ready","status":"False","reason":"KubeletNotReady"}]}},
 {"metadata":{"name":"w2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}
]}`

func TestReadiness(t *testing.T) {
	r, err := Readiness([]byte(nodesJSON))
	if err != nil {
		t.Fatal(err)
	}
	if !r["cp1"] || r["w1"] || !r["w2"] || len(r) != 3 {
		t.Fatalf("readiness = %v", r)
	}
}

func TestCheckReportsNotReadyAndMissing(t *testing.T) {
	err := Check([]string{"cp1", "w1", "w9"}, []byte(nodesJSON))
	if err == nil {
		t.Fatal("Check passed on a not-ready node")
	}
	for _, s := range []string{"w1 is not Ready", "w9 is not registered"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q lacks %q", err, s)
		}
	}
	if strings.Contains(err.Error(), "cp1") {
		t.Errorf("error names a healthy node: %v", err)
	}
}

func TestCheckPasses(t *testing.T) {
	if err := Check([]string{"cp1", "w2"}, []byte(nodesJSON)); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestReadinessBadJSON(t *testing.T) {
	if _, err := Readiness([]byte("not json")); err == nil {
		t.Fatal("no error on bad JSON")
	}
}
