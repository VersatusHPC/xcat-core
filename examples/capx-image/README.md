# capx osimage

The osimage that capx installs on a pool node. After the install, the node has
containerd, kubelet 1.36.4 and kubeadm, and runs `kubeadm init` or `kubeadm join` from
Cluster API bootstrap data.

| File | Where it goes on the MN |
|---|---|
| `capx.alma9.pkglist` | `/install/custom/install/alma/` (OS packages, cloud-init) |
| `capx.alma9.otherpkgs.pkglist` | `/install/custom/install/alma/` |
| `capx-k8s-prep` | `/install/postscripts/` |
| `capx-kubelet-shutdown.conf` | `/install/postscripts/` (kubelet drop-in, installed by `capx-k8s-prep`) |

The Kubernetes and containerd RPMs come from a local repo in the otherpkgdir:

```
D=/install/post/otherpkgs/alma9.8/x86_64/capx-k8s
mkdir -p $D && cd $D
dnf download --disablerepo='*' \
  --repofrompath=k8s,https://pkgs.k8s.io/core:/stable:/v1.36/rpm/ \
  --repofrompath=docker,https://download.docker.com/linux/centos/9/x86_64/stable/ \
  --arch x86_64 kubelet-1.36.4 kubeadm-1.36.4 kubectl-1.36.4 cri-tools kubernetes-cni containerd.io
createrepo_c .
chdef -t osimage alma9.8-x86_64-install-capx \
  pkglist=/install/custom/install/alma/capx.alma9.pkglist \
  otherpkglist=/install/custom/install/alma/capx.alma9.otherpkgs.pkglist \
  postbootscripts=otherpkgs,capx-k8s-prep
```

xCAT runs the osimage postbootscripts before the node postbootscripts, so the osimage
lists `otherpkgs` itself. `capx-k8s-prep` must run after it.

`capx-kubelet-shutdown.conf` turns on graceful node shutdown. Without it, a control
plane takes about 90 s to power off: systemd stops all containers at once, and
kube-apiserver waits for the stopped etcd until the systemd stop timeout. With it, the
kubelet stops kube-vip and the other pods first, then etcd and kube-apiserver, and
`rpower softoff` ends in about 15 s.

The bootstrap data must use `## template: jinja` and read the node name and the provider
ID from the NoCloud meta-data: `{{ ds.meta_data.local_hostname }}` and
`{{ ds.meta_data.provider_id }}`. It must write
`/run/cluster-api/bootstrap-success.complete` when it succeeds.
`kubeadm-bootstrap.py` writes such data for a lab test.

## A second Kubernetes version

One osimage per version. For 1.36.8 (`p4-c4-img.sh` on the lab MN):

```
V=1.36.8 B=/install/post/otherpkgs/alma9.8/x86_64
mkdir -p $B/capx-k8s-$V && cd $B/capx-k8s-$V
dnf download --disablerepo='*' --repofrompath=k8s,https://pkgs.k8s.io/core:/stable:/v1.36/rpm/ \
  --arch x86_64 kubelet-$V kubeadm-$V kubectl-$V
cp -p ../capx-k8s/{containerd.io,cri-tools,kubernetes-cni}-*.rpm . && createrepo_c .
cp capx.alma9.v$V.otherpkgs.pkglist /install/custom/install/alma/
lsdef -t osimage alma9.8-x86_64-install-capx -z \
  | sed "s/^alma9.8-x86_64-install-capx:/alma9.8-x86_64-install-capx-v$V:/; \
         s#otherpkglist=.*#otherpkglist=/install/custom/install/alma/capx.alma9.v$V.otherpkgs.pkglist#" \
  | mkdef -z
```

A separate repo directory per version keeps the version fixed: with two versions in one
repo, `otherpkgs` installs the newest.
