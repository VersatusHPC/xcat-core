# capx: Cluster API on xCAT pool nodes

How to install the capx provider on a management cluster and create a workload
cluster. Measured on the xcat141 lab (xcat-internal #462, Phase 4).

## Parts

| Part | Where it runs |
|---|---|
| `xcat-k8s serve` (infrastructure API) | the xCAT MN |
| `capx-controller` (XCATCluster and XCATMachine controllers) | the management cluster, Deployment on the control planes |
| Cluster API core, kubeadm bootstrap and control plane, cert-manager | the management cluster |
| capx osimage | `../capx-image/README.md` |

## 0. The infrastructure API on the MN

Run `serve` from a persistent unit. A `systemd-run` unit is transient: `systemctl stop`
deletes it, and a reboot of the MN loses it. `serve-unit` takes the `serve` flags and
prints the unit, with absolute paths and this binary:

```
xcat-k8s serve-unit -o /root/k8s-inv/inventory.ini -kubespray-dir /root/kubespray \
  -ansible-playbook /root/ks-venv/bin/ansible-playbook -interval 10s \
  > /etc/systemd/system/xcat-k8s-api.service
systemctl daemon-reload
systemctl enable --now xcat-k8s-api
```

The unit starts after xcatd at boot and restarts `serve` when it exits with an error.
A stop or a restart leaves a running operation Interrupted; capx starts it again.

## 1. Cluster API on the management cluster

```
clusterctl init --bootstrap kubeadm --control-plane kubeadm
```

`clusterctl init` puts the controllers on any node, and cert-manager has no
control-plane toleration, so it can run only on a worker. Pool nodes are reinstalled,
so move the controllers to the control planes before the first workload cluster.
`pin-cp.json` adds a control-plane node selector and toleration and keeps the other
selectors:

```
for ns in cert-manager capi-system capi-kubeadm-bootstrap-system capi-kubeadm-control-plane-system; do
  for d in $(kubectl -n $ns get deploy -o name); do
    kubectl -n $ns patch $d --type merge --patch-file pin-cp.json
  done
  kubectl -n $ns rollout status deploy --timeout 300s
done
kubectl get pods -A -o wide | grep -E 'capi|cert-manager'   # NODE: control planes only
```

`clusterctl init` and `clusterctl upgrade apply` write the Deployments again. Apply
the pin again after each. On xcat141 an upgrade from v1.15.0 to v1.15.1 dropped the pin,
and all three Cluster API controllers started on pool nodes.

## 2. CRDs and RBAC

```
kubectl apply -f capx/config/crd/ -f capx/config/rbac-capi-aggregate.yaml
kubectl create namespace capx-system   # leader election Lease
```

The ClusterRole aggregates into the Cluster API manager roles, so Cluster API can
read and clone XCATCluster, XCATMachine and XCATMachineTemplate objects.

## 3. capx-controller

Run it in the management cluster: `../../capx/config/manager/README.md`. The
controller keeps no state of its own. After a restart or a leader change it finds each
node and operation from the reservation owner, so a new leader does not start a second
install.

It can also run on the MN as a systemd unit, with a kubeconfig:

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
- Failed install: a failed XCATMachine sets its `Ready` condition `False` with the reason
  (`ProvisionFailed`, `BootstrapUnreachable`, `ReservationLost`). Cluster API copies it into
  the Machine `InfrastructureReady` condition; the Machine phase stays `Provisioning`. To let
  KCP or a MachineSet replace the machine, check the reason, not the time: `Ready False`
  starts at `Waiting`, so a timeout on it counts the install too. A capx install takes 9
  to 11 min, longer than the default `nodeStartupTimeoutSeconds` (600), which replaces a
  machine that has no node yet. Set it above the install time. `c3.yaml` carries this check
  for its control plane (`c3-cp`) and for its workers (`c3-md`, which also replaces a worker
  whose node is `Ready Unknown` for 5 min).

  ```yaml
  apiVersion: cluster.x-k8s.io/v1beta2
  kind: MachineHealthCheck
  metadata: {name: c1-cp, namespace: capx-lab}
  spec:
    clusterName: c1
    selector:
      matchLabels: {cluster.x-k8s.io/control-plane: ""}
    checks:
      nodeStartupTimeoutSeconds: 1800  # the default 600 is shorter than an install
      unhealthyExpressions:
      - expression: machine.has_condition("InfrastructureReady", "False", "ProvisionFailed")
        message: capx could not install the node   # required
  ```

## 5. A rolling Kubernetes upgrade

`c3.yaml` is a cluster whose control plane can move. A rolling upgrade replaces each
machine with a new one on another node, so the endpoint of `c1.yaml` (a node address)
stops working when the control-plane machine moves. In `c3.yaml` the endpoint is a
virtual IP that kube-vip holds on the active control-plane node (ARP mode). Choose the
VIP on the provision network, out of the DHCP range.

In a control-plane move the API on the VIP stops for about the kube-vip lease duration.
The old kube-vip does not release its Lease when it stops, so the new holder waits for
the old record to expire. `c3.yaml` uses the kube-vip defaults (lease 5 s, renew 3 s,
retry 1 s); on the lab the API was down 5.5 s, against 16 s with a 15 s lease. The new
holder reads the duration from the record of the old holder, so a change of these values
takes effect from the second move after the change.

With `spec.controlPlaneVIPLease` on the XCATCluster, capx moves the VIP before the old
node stops serving. capx puts the pre-terminate hook
`pre-terminate.delete.hook.machine.cluster.x-k8s.io/capx-vip-handover` on each
control-plane Machine. When the Machine is deleted, capx writes the kube-vip Lease to
another Ready control plane whose `kube-vip-<node>` pod is Ready, and removes the hook one
lease duration later. The kubeadm control-plane provider removes the etcd member only
after the other pre-terminate hooks are gone. With no target, or after 3 min without the
workload cluster, capx removes the hook and the move works as before. capx reads the
Secret `<cluster>-kubeconfig`, the Cluster, and patches Machines. The ServiceAccount in
`capx/config/manager/capx-controller.yaml` has these rights.

Each Kubernetes version has its own osimage: the kubelet and kubeadm come from the
otherpkgs repo of the image (`../capx-image/README.md`, one repo directory per version).
The machine template names the image; the KubeadmControlPlane and the MachineDeployment
name the version.

```
kubectl apply -f c3-upgrade-v1.36.8.yaml
kubectl -n capx-lab patch kubeadmcontrolplane c3-cp --type merge -p \
  '{"spec":{"version":"v1.36.8","machineTemplate":{"spec":{"infrastructureRef":
    {"apiGroup":"infrastructure.cluster.x-k8s.io","kind":"XCATMachineTemplate","name":"c3-cp-v1.36.8"}}}}}'
# when the control plane is done:
kubectl -n capx-lab patch machinedeployment c3-md --type merge -p \
  '{"spec":{"template":{"spec":{"version":"v1.36.8","infrastructureRef":
    {"apiGroup":"infrastructure.cluster.x-k8s.io","kind":"XCATMachineTemplate","name":"c3-md-v1.36.8"}}}}}'
```

- The control-plane rollout adds one machine before it deletes one (surge 1), so it
  needs one free pool node in group `capx-cp`. With no free node the new machine stays
  `Pending` and the rollout waits.
- The worker rollout of `c3-md` deletes one machine before it adds one (`maxSurge: 0`,
  `maxUnavailable: 1`), so it needs no free node and the cluster has one worker less
  during the move. Keep it so: with surge 1 and no free node, a worker installed from a
  broken template is never replaced. Cluster API does not remediate a machine of the old
  MachineSet during a rollout (`OwnerRemediated False: pending removal due to rollout`),
  and that machine keeps its node.
- The deleted machine's node is powered off and released, and the next rollout can use it.
