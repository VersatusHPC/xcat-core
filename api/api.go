// Package api serves infra.Provider over HTTPS with JSON, and Client consumes it.
//
//	GET    /v1/nodes?group=G&available=true   inventory
//	GET    /v1/nodes/{id}
//	GET    /v1/nodes/{id}/status               power, xCAT status, reservation, operation
//	PUT    /v1/nodes/{id}/reservation          {"owner"}            reserve (idempotent)
//	DELETE /v1/nodes/{id}/reservation?owner=O                       release (idempotent)
//	POST   /v1/nodes/{id}/provision            {"owner","image"}    202 + operation
//	POST   /v1/nodes/{id}/power                {"owner","state"}    202 + operation
//	GET    /v1/operations?node=N
//	GET    /v1/operations/{id}
//
// Every request carries "Authorization: Bearer <token>". A POST may carry an
// Idempotency-Key header. Errors are {"error":{"reason","message","node"}}.
package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/reserve"
)

// Server serves a Provider.
type Server struct {
	Provider infra.Provider
	Tokens   map[string]string // token -> principal
	Audit    io.Writer         // one JSON line per mutating or refused request
	Now      func() time.Time
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler { return http.NotFoundHandler() }

// LoadTokens reads "token principal" lines.
func LoadTokens(path string) (map[string]string, error) { return nil, errors.New("not implemented") }

// Client implements infra.Provider over the API.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

var _ infra.Provider = (*Client)(nil)

var errTODO = errors.New("not implemented")

func (c *Client) ListNodes(ctx context.Context, f infra.Filter) ([]infra.Node, error) {
	return nil, errTODO
}
func (c *Client) GetNode(ctx context.Context, id string) (infra.Node, error) {
	return infra.Node{}, errTODO
}
func (c *Client) Reserve(ctx context.Context, id, owner string) (reserve.Reservation, error) {
	return reserve.Reservation{}, errTODO
}
func (c *Client) Release(ctx context.Context, id, owner string) error { return errTODO }
func (c *Client) Provision(ctx context.Context, id, image, owner string) (infra.Operation, error) {
	return infra.Operation{}, errTODO
}
func (c *Client) GetStatus(ctx context.Context, id string) (infra.NodeStatus, error) {
	return infra.NodeStatus{}, errTODO
}
func (c *Client) SetPower(ctx context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error) {
	return infra.Operation{}, errTODO
}
func (c *Client) GetOperation(ctx context.Context, id string) (infra.Operation, error) {
	return infra.Operation{}, errTODO
}
func (c *Client) ListOperations(ctx context.Context, node string) ([]infra.Operation, error) {
	return nil, errTODO
}
