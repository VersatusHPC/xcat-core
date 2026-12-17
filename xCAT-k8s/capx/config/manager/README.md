# capx-controller in the management cluster

`capx-controller.yaml` runs capx-controller as a Deployment: two replicas on the
control planes, one active through the Lease
`capx-system/capx-controller.infrastructure.cluster.x-k8s.io`. The ServiceAccount
`capx-controller` has only the rights that the controllers use
(`capx/controller/manager_test.go` holds them down).

## 1. Image

The lab has no registry. Build a one-file image and import it into containerd on each
control plane. `crane append` with no base image writes a config without `os` and
`architecture`, and `ctr images import` then skips the image (`image might be filtered
out`), so set both in the config before the import.

```
CGO_ENABLED=0 go build -trimpath -o img/capx-controller ./cmd/capx-controller
tar -C img --owner=0 --group=0 -cf layer.tar capx-controller
crane append -f layer.tar -t localhost/capx-controller:dev -o capx-controller.tar
# set "os":"linux","architecture":"amd64" in the config file of the tarball (rename it
# to its new sha256 and update manifest.json), then on each control plane:
ctr -n k8s.io images import capx-controller.tar
```

With a registry, set `image:` to it and `imagePullPolicy: IfNotPresent`.

## 2. API credentials

```
kubectl -n capx-system create secret generic capx-controller-api \
  --from-file=token=<API token file> --from-file=ca.pem=/etc/xcat/cert/ca.pem
```

Set `-api` and `-tls-server-name` in the Deployment to the MN address and the name in
the API certificate.

## 3. Install, and move from the MN unit

```
kubectl apply -f capx-controller.yaml
systemctl stop capx-controller        # the old unit on the MN, if any
```

The replicas wait for the Lease while the MN unit holds it. A capx-controller older
than this manifest keeps the Lease when it stops, so the first replica takes over
after the Lease expires (about 18 s on the lab). A replica of this version gives the
Lease up when it stops; the next replica took over in 1 s.
