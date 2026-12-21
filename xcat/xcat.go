// Package xcat reads node and network definitions through the xCAT command line.
// It never reads the xCAT database directly.
package xcat

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
)

// Object is one stanza of `lsdef -z` output.
type Object struct {
	Name  string
	Attrs map[string]string
}

// Node is the subset of an xCAT node definition the integration uses.
type Node struct {
	Name    string
	IP      string
	Groups  []string
	OSImage string
	OS      string
	Attrs   map[string]string
}

// Network is an xCAT network definition.
type Network struct {
	Name      string
	Net       string
	Mask      string
	Gateway   string
	Interface string
}

// Client is the xCAT access the integration needs. A mock stands in for unit tests.
type Client interface {
	ListNodes(ctx context.Context, noderange string) ([]Node, error)
	ListNetworks(ctx context.Context) ([]Network, error)
}

// Runner runs a command and returns its standard output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExecRunner runs commands on the local host.
type ExecRunner struct{}

// Run runs name with args. A failure carries the command's standard error.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// LsdefClient implements Client with lsdef.
type LsdefClient struct{ Runner Runner }

// ParseStanza parses `lsdef -z` output. A stanza starts with "name:" in column one;
// its attributes are indented "key=value" lines. Values can contain '=' and ','.
func ParseStanza(r io.Reader) ([]Object, error) {
	var objs []Object
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if text[0] != ' ' && text[0] != '\t' && strings.HasSuffix(trimmed, ":") {
			objs = append(objs, Object{Name: strings.TrimSuffix(trimmed, ":"), Attrs: map[string]string{}})
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: not key=value: %q", line, trimmed)
		}
		if len(objs) == 0 {
			return nil, fmt.Errorf("line %d: attribute before any object", line)
		}
		objs[len(objs)-1].Attrs[k] = v
	}
	return objs, sc.Err()
}

// NodeFromObject maps a node stanza onto Node. provmethod holds the osimage name.
func NodeFromObject(o Object) Node {
	n := Node{Name: o.Name, IP: o.Attrs["ip"], OSImage: o.Attrs["provmethod"], OS: o.Attrs["os"], Attrs: o.Attrs}
	for _, g := range strings.Split(o.Attrs["groups"], ",") {
		if g = strings.TrimSpace(g); g != "" {
			n.Groups = append(n.Groups, g)
		}
	}
	return n
}

// InGroup reports whether the node is a member of group g.
func (n Node) InGroup(g string) bool {
	for _, x := range n.Groups {
		if x == g {
			return true
		}
	}
	return false
}

func (c *LsdefClient) lsdef(ctx context.Context, args ...string) ([]Object, error) {
	out, err := c.Runner.Run(ctx, "lsdef", args...)
	if err != nil {
		return nil, fmt.Errorf("lsdef %s: %w", strings.Join(args, " "), err)
	}
	return ParseStanza(bytes.NewReader(out))
}

// ListNodes returns the nodes in noderange, in lsdef order. An empty noderange lists every node.
func (c *LsdefClient) ListNodes(ctx context.Context, noderange string) ([]Node, error) {
	args := []string{"-t", "node", "-z"}
	if noderange != "" {
		args = append(args, noderange)
	}
	objs, err := c.lsdef(ctx, args...)
	if err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(objs))
	for _, o := range objs {
		nodes = append(nodes, NodeFromObject(o))
	}
	return nodes, nil
}

// ListNetworks returns every xCAT network definition.
func (c *LsdefClient) ListNetworks(ctx context.Context) ([]Network, error) {
	objs, err := c.lsdef(ctx, "-t", "network", "-z")
	if err != nil {
		return nil, err
	}
	nets := make([]Network, 0, len(objs))
	for _, o := range objs {
		nets = append(nets, Network{Name: o.Name, Net: o.Attrs["net"], Mask: o.Attrs["mask"],
			Gateway: o.Attrs["gateway"], Interface: o.Attrs["mgtifname"]})
	}
	return nets, nil
}

// SiteDomain returns site.domain, or "" when it is not set.
func (c *LsdefClient) SiteDomain(ctx context.Context) (string, error) {
	objs, err := c.lsdef(ctx, "-t", "site", "-z", "clustersite")
	if err != nil {
		return "", err
	}
	if len(objs) == 0 {
		return "", nil
	}
	return objs[0].Attrs["domain"], nil
}

// IPNet returns the network as a net.IPNet, or nil when net or mask does not parse.
func (n Network) IPNet() *net.IPNet {
	ip := net.ParseIP(n.Net).To4()
	m := net.ParseIP(n.Mask).To4()
	if ip == nil || m == nil {
		return nil
	}
	return &net.IPNet{IP: ip.Mask(net.IPMask(m)), Mask: net.IPMask(m)}
}

// Contains reports whether ip is on this network.
func (n Network) Contains(ip string) bool {
	in, a := n.IPNet(), net.ParseIP(ip)
	return in != nil && a != nil && in.Contains(a)
}

// PrefixLen returns the mask length, or 0 when the mask does not parse.
func (n Network) PrefixLen() int {
	in := n.IPNet()
	if in == nil {
		return 0
	}
	l, _ := in.Mask.Size()
	return l
}
