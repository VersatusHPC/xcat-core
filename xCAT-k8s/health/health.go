// Package health checks Kubernetes node readiness from `kubectl get nodes -o json`.
package health

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

type nodeList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"conditions"`
		} `json:"status"`
	} `json:"items"`
}

// Readiness maps each registered node to whether its Ready condition is True.
func Readiness(data []byte) (map[string]bool, error) {
	var l nodeList
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("parse kubectl get nodes: %w", err)
	}
	r := make(map[string]bool, len(l.Items))
	for _, it := range l.Items {
		r[it.Metadata.Name] = false
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" {
				r[it.Metadata.Name] = c.Status == "True"
			}
		}
	}
	return r, nil
}

// WaitsForNetwork reports whether a node is not Ready because the network plugin is not
// installed (the kubelet puts NetworkReady=false in the Ready message), and returns the
// sorted names of all registered nodes. Bad JSON is false.
func WaitsForNetwork(data []byte) (bool, []string) {
	var l nodeList
	if json.Unmarshal(data, &l) != nil {
		return false, nil
	}
	waits := false
	var names []string
	for _, it := range l.Items {
		names = append(names, it.Metadata.Name)
		for _, c := range it.Status.Conditions {
			if c.Type == "Ready" && c.Status != "True" && strings.Contains(c.Message, "NetworkReady=false") {
				waits = true
			}
		}
	}
	sort.Strings(names)
	return waits, names
}

// Check fails unless every expected node is registered and Ready.
func Check(expected []string, data []byte) error {
	r, err := Readiness(data)
	if err != nil {
		return err
	}
	exp := append([]string(nil), expected...)
	sort.Strings(exp)
	var errs []error
	for _, n := range exp {
		ready, ok := r[n]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s is not registered", n))
		case !ready:
			errs = append(errs, fmt.Errorf("%s is not Ready", n))
		}
	}
	return errors.Join(errs...)
}

// NodeState is the part of one Kubernetes node object that the lifecycle steps read.
type NodeState struct {
	Name          string
	Ready         bool
	BootID        string
	Unschedulable bool
}

// Node parses `kubectl get node <name> -o json`.
func Node(data []byte) (NodeState, error) {
	var n struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Unschedulable bool `json:"unschedulable"`
		} `json:"spec"`
		Status struct {
			NodeInfo struct {
				BootID string `json:"bootID"`
			} `json:"nodeInfo"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal(data, &n); err != nil {
		return NodeState{}, fmt.Errorf("parse kubectl get node: %w", err)
	}
	s := NodeState{Name: n.Metadata.Name, BootID: n.Status.NodeInfo.BootID, Unschedulable: n.Spec.Unschedulable}
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			s.Ready = c.Status == "True"
		}
	}
	return s, nil
}

// Clock reads `chronyc -c tracking` from node and fails unless chronyd is synchronised
// and its estimate of the system clock error is within max.
func Clock(node string, data []byte, max time.Duration) error {
	f := strings.Split(strings.TrimSpace(string(data)), ",")
	if len(f) < 14 {
		return fmt.Errorf("%s: cannot read chronyc tracking: %q", node, strings.TrimSpace(string(data)))
	}
	if f[len(f)-1] == "Not synchronised" {
		return fmt.Errorf("%s clock is not synchronised", node)
	}
	sec, err := strconv.ParseFloat(f[4], 64)
	if err != nil {
		return fmt.Errorf("%s: cannot read chronyc tracking: system time %q", node, f[4])
	}
	off := time.Duration(math.Abs(sec) * float64(time.Second))
	if off > max {
		return fmt.Errorf("%s clock is off by %v (limit %v)", node, off.Round(100*time.Millisecond), max)
	}
	return nil
}
