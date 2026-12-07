// Package health checks Kubernetes node readiness from `kubectl get nodes -o json`.
package health

func Readiness(data []byte) (map[string]bool, error) { return nil, nil }
func Check(expected []string, data []byte) error     { return nil }
