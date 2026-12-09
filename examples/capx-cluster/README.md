# capx: Cluster API on xCAT pool nodes

How to install the capx provider on a management cluster and create a workload
cluster. Measured on the xcat141 lab (xcat-internal #462, Phase 4).

## Parts

| Part | Where it runs |
|---|---|
| `xcat-k8s serve` (infrastructure API) | the xCAT MN |
| `capx-controller` (XCATCluster and XCATMachine controllers) | the xCAT MN, systemd unit |
| Cluster API core, kubeadm bootstrap and control plane, cert-manager | the management cluster |
| capx osimage | `../capx-image/README.md` |

## 1. Cluster API on the management cluster

```
clusterctl init --bootstrap kubeadm --control-plane kubeadm
```

`clusterctl init` puts the controllers on any node. Pool nodes are reinstalled, so
move the controllers to the control planes before the first workload cluster:

```
P='{"spec":{"template":{"spec":{"nodeSelector":{"node-role.kubernetes.io/control-plane":""},
  "tolerations":[{"key":"node-role.kubernetes.io/control-plane","operator":"Exists","effect":"NoSchedule"}]}}}}'
for ns in cert-manager capi-system capi-kubeadm-bootstrap-system capi-kubeadm-control-plane-system; do
  for d in $(kubectl -n $ns get deploy -o name); do kubectl -n $ns patch $d --type merge -p "$P"; done
done
```

## 2. CRDs and RBAC

```
kubectl apply -f capx/config/crd/ -f capx/config/rbac-capi-aggregate.yaml
kubectl create namespace capx-system   # leader election Lease
```

The ClusterRole aggregates into the Cluster API manager roles, so Cluster API can
read and clone XCATCluster, XCATMachine and XCATMachineTemplate objects.

## 3. capx-controller on the MN

```
go build -o /usr/local/bin/capx-controller ./cmd/capx-controller
restorecon /usr/local/bin/capx-controller
systemd-run --unit capx-controller -p Restart=always -p RestartSec=5 \
  -E KUBECONFIG=/root/.kube/config \
  /usr/local/bin/capx-controller -api https://<mn-ip>:8843 -tls-server-name <mn-hostname> \
  -token-file /root/capx/token -ca-file /etc/xcat/cert/ca.pem -leader-elect
```

- `restorecon`: a binary built under `/root` and moved keeps its old SELinux type,
  and systemd cannot run it (`status=203/EXEC`, `Permission denied`).
- `-tls-server-name`: the API certificate names only the MN host name.
- `Restart=always`: the controller keeps no state of its own. After a restart it finds
  each node and operation from the reservation owner, so a crash during an install
  does not start a second install.

## 4. A workload cluster

`c1.yaml`: one kubeadm control plane on a node in group `capx-cp`, one worker in group
`capx-md`. The XCATCluster carries the control-plane endpoint: xCAT has no load
balancer, so the endpoint is the address of the control-plane node.

```
kubectl -n capx-lab create configmap flannel --from-file=flannel.yaml=kube-flannel.yml
kubectl apply -f c1.yaml
clusterctl describe cluster c1 -n capx-lab
```

- Scale: `kubectl -n capx-lab scale machinedeployment c1-md --replicas N`. A machine
  with no free node stays `Pending` and starts no operation.
- Replace: a MachineHealthCheck on `c1-md` deletes an unhealthy machine. capx powers the
  node off and releases it, and the new machine takes the next free node.
- Delete: `kubectl -n capx-lab delete cluster c1` powers off and releases every node.
