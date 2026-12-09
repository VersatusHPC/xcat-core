#!/usr/bin/python3
# kubeadm-bootstrap.py init|join DIR ENDPOINT: kubeadm cloud-config in the form of the Cluster API
# kubeadm bootstrap provider. DIR holds ca.crt, ca.key, token and hash. Lab use only:
# in a real cluster the Cluster API kubeadm bootstrap provider writes this data.
import sys, textwrap
kind, d, ep = sys.argv[1], sys.argv[2], sys.argv[3]
rd = lambda f: open(f"{d}/{f}").read().strip()
tok, h = rd("token"), rd("hash")
def wf(path, perm, content):
    return f"- path: {path}\n  owner: root:root\n  permissions: '{perm}'\n  content: |\n" + textwrap.indent(content.rstrip() + "\n", "    ")
reg = """nodeRegistration:
  name: '{{ ds.meta_data.local_hostname }}'
  criSocket: unix:///var/run/containerd/containerd.sock
  kubeletExtraArgs:
  - name: provider-id
    value: '{{ ds.meta_data.provider_id }}'
"""
if kind == "init":
    cfg = f"""---
apiVersion: kubeadm.k8s.io/v1beta4
kind: ClusterConfiguration
kubernetesVersion: v1.36.4
clusterName: capx-lab
controlPlaneEndpoint: {ep}
networking:
  podSubnet: 10.244.0.0/16
  serviceSubnet: 10.96.0.0/12
---
apiVersion: kubeadm.k8s.io/v1beta4
kind: InitConfiguration
bootstrapTokens:
- token: {tok}
  ttl: 2h0m0s
{reg}"""
    files = wf("/etc/kubernetes/pki/ca.crt", "0640", rd("ca.crt")) + wf("/etc/kubernetes/pki/ca.key", "0600", rd("ca.key"))
    cmd = "kubeadm init --config /run/kubeadm/kubeadm.yaml"
else:
    cfg = f"""---
apiVersion: kubeadm.k8s.io/v1beta4
kind: JoinConfiguration
discovery:
  bootstrapToken:
    apiServerEndpoint: {ep}
    token: {tok}
    caCertHashes:
    - sha256:{h}
{reg}"""
    files = ""
    cmd = "kubeadm join --config /run/kubeadm/kubeadm-join-config.yaml"
path = "/run/kubeadm/kubeadm.yaml" if kind == "init" else "/run/kubeadm/kubeadm-join-config.yaml"
print("## template: jinja\n#cloud-config\nwrite_files:\n" + files + wf(path, "0640", cfg)
      + wf("/run/cluster-api/placeholder", "0640", "This file is created by the capx lab bootstrap.")
      + f"runcmd:\n- '{cmd} && echo success > /run/cluster-api/bootstrap-success.complete'")
