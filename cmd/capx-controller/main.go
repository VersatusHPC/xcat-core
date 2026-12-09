// Command capx-controller runs the XCATCluster and XCATMachine controllers (xcat-internal #462 Phase 4).
// It talks to the management cluster with a kubeconfig and to the xCAT infrastructure
// API with a bearer token.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/VersatusHPC/xcat-k8s/api"
	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
	"github.com/VersatusHPC/xcat-k8s/capx/controller"
)

func main() {
	url := flag.String("api", "", "URL of the xCAT infrastructure API, e.g. https://mn:8843")
	tokenFile := flag.String("token-file", "", "file with the API bearer token")
	caFile := flag.String("ca-file", "", "CA certificate of the API (PEM)")
	serverName := flag.String("tls-server-name", "", "name in the API certificate, when -api names an IP address")
	ttl := flag.Duration("reservation-ttl", 15*time.Minute, "reservation limit; the controller renews at a third of it")
	poll := flag.Duration("poll", 15*time.Second, "requeue interval while an operation runs")
	leader := flag.Bool("leader-elect", false, "use a Lease so that one of several replicas reconciles")
	flag.Parse()
	ctrl.SetLogger(zap.New())
	if err := run(*url, *tokenFile, *caFile, *serverName, *ttl, *poll, *leader); err != nil {
		fmt.Fprintln(os.Stderr, "capx-controller:", err)
		os.Exit(1)
	}
}

func run(url, tokenFile, caFile, serverName string, ttl, poll time.Duration, leader bool) error {
	if url == "" || tokenFile == "" || caFile == "" {
		return fmt.Errorf("-api, -token-file and -ca-file are required")
	}
	tok, err := os.ReadFile(tokenFile)
	if err != nil {
		return err
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s: no certificate", caFile)
	}
	c := &api.Client{BaseURL: url, Token: strings.TrimSpace(string(tok)), HTTP: &http.Client{
		Timeout:   time.Minute,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12}},
	}}
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return err
	}
	if err := v1.AddToScheme(s); err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  s,
		Metrics:                 metricsserver.Options{BindAddress: "0"},
		LeaderElection:          leader,
		LeaderElectionID:        "capx-controller.infrastructure.cluster.x-k8s.io",
		LeaderElectionNamespace: "capx-system",
	})
	if err != nil {
		return err
	}
	r := &controller.Reconciler{Client: mgr.GetClient(), Capx: &capx.Reconciler{Infra: c, TTL: ttl, Poll: poll}}
	if err := r.SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&controller.ClusterReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
