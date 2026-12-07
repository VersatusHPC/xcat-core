// Package xcat reads node and network definitions through the xCAT command line.
// It never reads the xCAT database directly.
package xcat

import (
	"context"
	"io"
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

// LsdefClient implements Client with lsdef.
type LsdefClient struct{ Runner Runner }

func ParseStanza(r io.Reader) ([]Object, error)                                 { return nil, nil }
func NodeFromObject(o Object) Node                                              { return Node{} }
func (n Node) InGroup(g string) bool                                            { return false }
func (c *LsdefClient) ListNodes(ctx context.Context, nr string) ([]Node, error) { return nil, nil }
func (c *LsdefClient) ListNetworks(ctx context.Context) ([]Network, error)      { return nil, nil }
func (n Network) Contains(ip string) bool                                       { return false }
func (n Network) PrefixLen() int                                                { return 0 }
