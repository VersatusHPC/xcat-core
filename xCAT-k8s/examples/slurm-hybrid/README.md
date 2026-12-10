# Hybrid nodes: kubelet and a native slurmd

xcat-internal #462 Phase 5. A hybrid node is a Kubernetes worker that also runs a
native `slurmd`, so slurm-bridge can send pods to Slurm and Slurm can run its own jobs
on the same node. Measured on the xcat141 lab.

## Slurm packages

EPEL 9 ships Slurm 22.05; slurm-bridge needs 25.11 or later. Build the RPMs from the
SchedMD tarball (`p5-slurm-build.sh` on the lab MN, about 4 min on 4 vCPUs):

```
rpmbuild -ta slurm-25.11.9.tar.bz2 --with slurmrestd --with jwt --with yaml
```

Build dependencies on EL9: rpm-build gcc make autoconf automake munge-devel pam-devel
readline-devel json-c-devel libyaml-devel libjwt-devel mariadb-devel perl-devel
perl-ExtUtils-MakeMaker dbus-devel lua-devel libcurl-devel (CRB and EPEL enabled).
Put the RPMs in `/install/post/otherpkgs/alma9.8/x86_64/slurm-25.11.9/`, add `libjwt`
(`dnf download libjwt`: it is in EPEL, and the nodes have no EPEL), and run `createrepo_c`
there.

## Controller on the MN

`slurmctld` and `munge` on the xCAT MN, `SlurmctldParameters=enable_configless`,
`select/cons_tres`, and a partition for the dynamic nodes:

```
NodeSet=hybrid Feature=hybrid
PartitionName=hybrid Nodes=hybrid Default=YES MaxTime=INFINITE State=UP
```

## slurmd on a hybrid node

```
chdef <node> -p groups=slurm-hybrid
xdsh <node> install -d -m 0700 /etc/munge
xdcp <node> /etc/munge/munge.key /etc/munge/munge.key
cp slurm-hybrid /install/postscripts/
updatenode <node> -P slurm-hybrid
```

The postscript creates the `slurm` user with the MN's uid (`SLURM_UID`, default 992):
configless `slurm.conf` names `SlurmUser=slurm`, and slurmd stops when the user is
missing. It installs slurmd of the same release from the MN repo and starts it as
`slurmd -Z --conf-server <MN> --conf Feature=hybrid`. The munge key is not in
`/install`, because any node can read `/install` over HTTP.

## Maintenance

`xcat-k8s` treats a node in group `slurm-hybrid` (`-hybrid-group`) as hybrid:
reboot, reprovision, power-off and remove run `scontrol update state=drain` first and
wait until Slurm runs no job on the node, then cordon and drain it in Kubernetes.
After the uncordon, `xcat-k8s` waits for slurmd to register and resumes the node in
Slurm. A Slurm job that does not end refuses the operation, and the node is resumed in
Slurm. `scontrol` runs on the MN, where `xcat-k8s serve` runs.
