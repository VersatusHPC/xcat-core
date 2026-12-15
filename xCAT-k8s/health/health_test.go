package health

import (
	"strings"
	"testing"
	"time"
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

func TestNodeReadsReadyBootIDAndCordon(t *testing.T) {
	data := `{"metadata":{"name":"w1"},"spec":{"unschedulable":true},
	 "status":{"nodeInfo":{"bootID":"b-123"},"conditions":[{"type":"Ready","status":"True"}]}}`
	s, err := Node([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if s != (NodeState{Name: "w1", Ready: true, BootID: "b-123", Unschedulable: true}) {
		t.Fatalf("state = %+v", s)
	}
	s, err = Node([]byte(`{"metadata":{"name":"w2"},"status":{"conditions":[{"type":"Ready","status":"Unknown"}]}}`))
	if err != nil || s.Ready || s.Unschedulable || s.Name != "w2" {
		t.Fatalf("state = %+v, err = %v", s, err)
	}
	if _, err := Node([]byte("not json")); err == nil {
		t.Fatal("Node accepted bad JSON")
	}
}

// chronyc -c tracking on xcat141 cp1 on 2026-12-15: its only server never answered.
const trackingUnsynced = "00000000,,0,0.000000000,0.000000000,0.000000000,0.000000000,0.000,0.000,0.000,1.000000000,1.000000000,0.0,Not synchronised\n"

func tracking(offset string) string {
	return "C0A88D01,192.168.141.1,4,1797313043.011160212," + offset + ",0.000012,0.000030,-3.210,0.001,0.050,0.000300000,0.000200000,64.2,Normal\n"
}

func TestClockRefusesAnUnsynchronisedNode(t *testing.T) {
	err := Clock("cp1", []byte(trackingUnsynced), time.Second)
	if err == nil || !strings.Contains(err.Error(), "cp1 clock is not synchronised") {
		t.Fatalf("err = %v", err)
	}
}

func TestClockAcceptsASynchronisedNodeWithinTheLimit(t *testing.T) {
	for _, off := range []string{"0.000250000", "-0.900000000"} {
		if err := Clock("cp1", []byte(tracking(off)), time.Second); err != nil {
			t.Fatalf("offset %s: err = %v", off, err)
		}
	}
}

func TestClockRefusesAnOffsetOverTheLimit(t *testing.T) {
	for _, off := range []string{"7.500000000", "-7.500000000"} {
		err := Clock("w1", []byte(tracking(off)), time.Second)
		if err == nil || !strings.Contains(err.Error(), "w1 clock is off by 7.5s (limit 1s)") {
			t.Fatalf("offset %s: err = %v", off, err)
		}
	}
}

func TestClockRefusesOutputItCannotRead(t *testing.T) {
	err := Clock("w1", []byte("506 Cannot talk to daemon\n"), time.Second)
	if err == nil || !strings.Contains(err.Error(), "w1: cannot read chronyc tracking") {
		t.Fatalf("err = %v", err)
	}
}
