// Package api serves infra.Provider over HTTPS with JSON, and Client consumes it.
//
//	GET    /v1/nodes?group=G&available=true   inventory (group repeats; all must match)
//	GET    /v1/nodes/{id}
//	GET    /v1/nodes/{id}/status               power, xCAT status, reservation, operation
//	GET    /v1/nodes/{id}/bootstrap            bootstrap state on the node (Succeeded, Running, Failed)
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
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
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

	auditMu sync.Mutex
}

var statusOf = map[string]int{
	infra.ReasonNotFound:        http.StatusNotFound,
	infra.ReasonInvalid:         http.StatusBadRequest,
	infra.ReasonUnauthorized:    http.StatusUnauthorized,
	infra.ReasonNotReserved:     http.StatusForbidden,
	infra.ReasonReservedByOther: http.StatusConflict,
	infra.ReasonBusy:            http.StatusConflict,
	infra.ReasonUnsafe:          http.StatusConflict,
	infra.ReasonIdempotency:     http.StatusUnprocessableEntity,
	infra.ReasonInternal:        http.StatusInternalServerError,
}

// exchange carries what the audit line needs from one request.
type exchange struct {
	principal, node, owner, op, reason string
	status                             int
}

type handlerFunc func(ctx context.Context, r *http.Request, x *exchange) (int, any, error)

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/nodes", s.wrap(s.listNodes))
	mux.Handle("GET /v1/nodes/{id}", s.wrap(s.getNode))
	mux.Handle("GET /v1/nodes/{id}/status", s.wrap(s.status))
	mux.Handle("GET /v1/nodes/{id}/bootstrap", s.wrap(s.bootstrapState))
	mux.Handle("PUT /v1/nodes/{id}/reservation", s.wrap(s.reserve))
	mux.Handle("DELETE /v1/nodes/{id}/reservation", s.wrap(s.release))
	mux.Handle("POST /v1/nodes/{id}/provision", s.wrap(s.provision))
	mux.Handle("POST /v1/nodes/{id}/power", s.wrap(s.power))
	mux.Handle("POST /v1/nodes/{id}/remove", s.wrap(s.remove))
	mux.Handle("POST /v1/nodes/{id}/add", s.wrap(s.add))
	mux.Handle("POST /v1/nodes/{id}/resume", s.wrap(s.resume))
	mux.Handle("GET /v1/operations", s.wrap(s.listOps))
	mux.Handle("GET /v1/operations/{id}", s.wrap(s.getOp))
	return mux
}

func (s *Server) principal(r *http.Request) string {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || tok == "" {
		return ""
	}
	found := ""
	for t, p := range s.Tokens {
		if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
			found = p
		}
	}
	return found
}

func (s *Server) wrap(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x := &exchange{node: r.PathValue("id")}
		if strings.HasPrefix(r.URL.Path, "/v1/operations/") {
			x.node, x.op = "", r.PathValue("id")
		}
		var (
			code int
			body any
			err  error
		)
		x.principal = s.principal(r)
		if x.principal == "" {
			err = infra.Errorf(infra.ReasonUnauthorized, "", "missing or unknown bearer token")
		} else {
			ctx := infra.WithPrincipal(r.Context(), x.principal)
			if k := r.Header.Get("Idempotency-Key"); k != "" {
				ctx = infra.WithIdempotencyKey(ctx, k)
			}
			code, body, err = h(ctx, r, x)
		}
		if err != nil {
			e := asError(err)
			code, body = statusOf[e.Reason], map[string]any{"error": e}
			if code == 0 {
				code = http.StatusInternalServerError
			}
			x.reason = e.Reason
		}
		if op, ok := body.(infra.Operation); ok {
			x.op = op.ID
			if code == http.StatusAccepted {
				w.Header().Set("Location", "/v1/operations/"+op.ID)
			}
		}
		x.status = code
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(body)
		if r.Method != http.MethodGet || code == http.StatusUnauthorized {
			s.audit(r, x)
		}
	})
}

func asError(err error) *infra.Error {
	var e *infra.Error
	if errors.As(err, &e) {
		return e
	}
	return &infra.Error{Reason: infra.ReasonInternal, Message: err.Error()}
}

func (s *Server) audit(r *http.Request, x *exchange) {
	if s.Audit == nil {
		return
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	line := map[string]any{"time": now().UTC().Format(time.RFC3339Nano), "principal": x.principal,
		"method": r.Method, "path": r.URL.Path, "remote": r.RemoteAddr, "status": x.status}
	for k, v := range map[string]string{"node": x.node, "owner": x.owner, "operation": x.op,
		"reason": x.reason, "idempotencyKey": r.Header.Get("Idempotency-Key")} {
		if v != "" {
			line[k] = v
		}
	}
	b, _ := json.Marshal(line)
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	s.Audit.Write(append(b, '\n'))
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return infra.Errorf(infra.ReasonInvalid, r.PathValue("id"), "request body: %v", err)
	}
	return nil
}

func (s *Server) listNodes(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	q := r.URL.Query()
	f := infra.Filter{Groups: q["group"], Available: q.Get("available") == "true"}
	ns, err := s.Provider.ListNodes(ctx, f)
	if ns == nil {
		ns = []infra.Node{}
	}
	return http.StatusOK, map[string]any{"items": ns}, err
}

func (s *Server) getNode(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	n, err := s.Provider.GetNode(ctx, x.node)
	return http.StatusOK, n, err
}

func (s *Server) status(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	st, err := s.Provider.GetStatus(ctx, x.node)
	return http.StatusOK, st, err
}

type ownerBody struct {
	Owner string `json:"owner"`
	Image string `json:"image,omitempty"`
	State string `json:"state,omitempty"`
	// Bootstrap is cloud-config for cloud-init on a provisioned pool node.
	Bootstrap []byte `json:"bootstrap,omitempty"`
	// TTLSeconds limits a reservation; 0 takes the server default.
	TTLSeconds int64 `json:"ttlSeconds,omitempty"`
}

func (s *Server) body(r *http.Request, x *exchange) (ownerBody, error) {
	var b ownerBody
	if err := decode(r, &b); err != nil {
		return b, err
	}
	x.owner = b.Owner
	if b.Owner == "" {
		return b, infra.Errorf(infra.ReasonInvalid, x.node, "owner is required")
	}
	return b, nil
}

func (s *Server) reserve(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	if b.TTLSeconds < 0 {
		return 0, nil, infra.Errorf(infra.ReasonInvalid, x.node, "ttlSeconds must not be negative")
	}
	res, err := s.Provider.Reserve(ctx, x.node, b.Owner, time.Duration(b.TTLSeconds)*time.Second)
	return http.StatusOK, res, err
}

func (s *Server) release(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	x.owner = r.URL.Query().Get("owner")
	if x.owner == "" {
		return 0, nil, infra.Errorf(infra.ReasonInvalid, x.node, "owner query parameter is required")
	}
	return http.StatusOK, map[string]string{"node": x.node, "state": "released"}, s.Provider.Release(ctx, x.node, x.owner)
}

func (s *Server) provision(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	if b.Image == "" {
		return 0, nil, infra.Errorf(infra.ReasonInvalid, x.node, "image is required")
	}
	if len(b.Bootstrap) > 0 {
		op, err := s.Provider.ProvisionWithBootstrap(ctx, x.node, b.Image, b.Owner, b.Bootstrap)
		return http.StatusAccepted, op, err
	}
	op, err := s.Provider.Provision(ctx, x.node, b.Image, b.Owner)
	return http.StatusAccepted, op, err
}

func (s *Server) power(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	switch infra.PowerState(b.State) {
	case infra.PowerOn, infra.PowerOff, infra.PowerReboot, infra.PowerCut:
	default:
		return 0, nil, infra.Errorf(infra.ReasonInvalid, x.node, "state %q: want on, off, reboot or cut", b.State)
	}
	op, err := s.Provider.SetPower(ctx, x.node, infra.PowerState(b.State), b.Owner)
	return http.StatusAccepted, op, err
}

func (s *Server) remove(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	op, err := s.Provider.Remove(ctx, x.node, b.Owner)
	return http.StatusAccepted, op, err
}

func (s *Server) add(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	op, err := s.Provider.Add(ctx, x.node, b.Image, b.Owner)
	return http.StatusAccepted, op, err
}

func (s *Server) resume(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	b, err := s.body(r, x)
	if err != nil {
		return 0, nil, err
	}
	op, err := s.Provider.Resume(ctx, x.node, b.Owner)
	return http.StatusAccepted, op, err
}

func (s *Server) bootstrapState(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	st, err := s.Provider.BootstrapState(ctx, x.node)
	return http.StatusOK, st, err
}

func (s *Server) listOps(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	ops, err := s.Provider.ListOperations(ctx, r.URL.Query().Get("node"))
	if ops == nil {
		ops = []infra.Operation{}
	}
	return http.StatusOK, map[string]any{"items": ops}, err
}

func (s *Server) getOp(ctx context.Context, r *http.Request, x *exchange) (int, any, error) {
	op, err := s.Provider.GetOperation(ctx, x.op)
	return http.StatusOK, op, err
}

// LoadTokens reads "token principal" lines. The file must not be readable by group or others.
func LoadTokens(path string) (map[string]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: mode %o; tokens must be readable by the owner only", path, st.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fs := strings.Fields(line)
		if len(fs) != 2 {
			return nil, fmt.Errorf("%s:%d: want \"token principal\"", path, n)
		}
		m[fs[0]] = fs[1]
	}
	return m, sc.Err()
}

// Client implements infra.Provider over the API.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

var _ infra.Provider = (*Client)(nil)

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if k := infra.IdempotencyKey(ctx); k != "" {
		req.Header.Set("Idempotency-Key", k)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error *infra.Error `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != nil {
			return e.Error
		}
		return &infra.Error{Reason: infra.ReasonInternal, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(data))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func esc(s string) string { return url.PathEscape(s) }

func (c *Client) ListNodes(ctx context.Context, f infra.Filter) ([]infra.Node, error) {
	q := url.Values{}
	for _, g := range f.Groups {
		q.Add("group", g)
	}
	if f.Available {
		q.Set("available", "true")
	}
	var out struct{ Items []infra.Node }
	err := c.do(ctx, "GET", "/v1/nodes?"+q.Encode(), nil, &out)
	return out.Items, err
}

func (c *Client) GetNode(ctx context.Context, id string) (infra.Node, error) {
	var n infra.Node
	return n, c.do(ctx, "GET", "/v1/nodes/"+esc(id), nil, &n)
}

func (c *Client) Reserve(ctx context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error) {
	var r reserve.Reservation
	return r, c.do(ctx, "PUT", "/v1/nodes/"+esc(id)+"/reservation", ownerBody{Owner: owner, TTLSeconds: int64(ttl / time.Second)}, &r)
}

func (c *Client) Release(ctx context.Context, id, owner string) error {
	return c.do(ctx, "DELETE", "/v1/nodes/"+esc(id)+"/reservation?owner="+url.QueryEscape(owner), nil, nil)
}

func (c *Client) Provision(ctx context.Context, id, image, owner string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/provision", ownerBody{Owner: owner, Image: image}, &op)
}

func (c *Client) GetStatus(ctx context.Context, id string) (infra.NodeStatus, error) {
	var st infra.NodeStatus
	return st, c.do(ctx, "GET", "/v1/nodes/"+esc(id)+"/status", nil, &st)
}

func (c *Client) SetPower(ctx context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/power", ownerBody{Owner: owner, State: string(s)}, &op)
}

func (c *Client) GetOperation(ctx context.Context, id string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "GET", "/v1/operations/"+esc(id), nil, &op)
}

func (c *Client) ListOperations(ctx context.Context, node string) ([]infra.Operation, error) {
	var out struct{ Items []infra.Operation }
	err := c.do(ctx, "GET", "/v1/operations?node="+url.QueryEscape(node), nil, &out)
	return out.Items, err
}

func (c *Client) Remove(ctx context.Context, id, owner string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/remove", ownerBody{Owner: owner}, &op)
}

func (c *Client) Add(ctx context.Context, id, image, owner string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/add", ownerBody{Owner: owner, Image: image}, &op)
}

func (c *Client) Resume(ctx context.Context, id, owner string) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/resume", ownerBody{Owner: owner}, &op)
}

func (c *Client) ProvisionWithBootstrap(ctx context.Context, id, image, owner string, bootstrap []byte) (infra.Operation, error) {
	var op infra.Operation
	return op, c.do(ctx, "POST", "/v1/nodes/"+esc(id)+"/provision", ownerBody{Owner: owner, Image: image, Bootstrap: bootstrap}, &op)
}

// BootstrapState reads the bootstrap state of pool node id.
func (c *Client) BootstrapState(ctx context.Context, id string) (infra.BootstrapStatus, error) {
	var st infra.BootstrapStatus
	return st, c.do(ctx, "GET", "/v1/nodes/"+esc(id)+"/bootstrap", nil, &st)
}
