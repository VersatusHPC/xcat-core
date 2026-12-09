# capx osimage

The osimage that capx installs on a pool node. After the install, the node has
containerd, kubelet 1.36.4 and kubeadm, and runs `kubeadm init` or `kubeadm join` from
Cluster API bootstrap data.

| File | Where it goes on the MN |
|---|---|
| `capx.alma9.pkglist` | `/install/custom/install/alma/` (OS packages, cloud-init) |
| `capx.alma9.otherpkgs.pkglist` | `/install/custom/install/alma/` |
| `capx-k8s-prep` | `/install/postscripts/` |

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

The bootstrap data must use `## template: jinja` and read the node name and the provider
ID from the NoCloud meta-data: `{{ ds.meta_data.local_hostname }}` and
`{{ ds.meta_data.provider_id }}`. It must write
`/run/cluster-api/bootstrap-success.complete` when it succeeds.
`kubeadm-bootstrap.py` writes such data for a lab test.
