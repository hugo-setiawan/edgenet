#!/usr/bin/env bash
# GCE startup script: containerd, kubeadm/kubelet/kubectl, Kata prerequisites.
# Runs on every node at boot. Idempotent.
set -euo pipefail
K8S_MINOR=${K8S_MINOR:-v1.37}
[ -f /var/lib/bench-node-ready ] && exit 0

swapoff -a
modprobe overlay; modprobe br_netfilter; modprobe vhost_vsock 2>/dev/null || true
cat >/etc/modules-load.d/k8s.conf <<M
overlay
br_netfilter
vhost_vsock
M
cat >/etc/sysctl.d/99-k8s.conf <<S
net.bridge.bridge-nf-call-iptables=1
net.bridge.bridge-nf-call-ip6tables=1
net.ipv4.ip_forward=1
S
sysctl --system >/dev/null

export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -yq containerd apt-transport-https ca-certificates curl gpg
mkdir -p /etc/containerd
containerd config default >/etc/containerd/config.toml
sed -i 's/SystemdCgroup = false/SystemdCgroup = true/' /etc/containerd/config.toml
systemctl restart containerd

mkdir -p /etc/apt/keyrings
curl -fsSL "https://pkgs.k8s.io/core:/stable:/${K8S_MINOR}/deb/Release.key" \
  | gpg --dearmor -o /etc/apt/keyrings/kubernetes.gpg
echo "deb [signed-by=/etc/apt/keyrings/kubernetes.gpg] https://pkgs.k8s.io/core:/stable:/${K8S_MINOR}/deb/ /" \
  >/etc/apt/sources.list.d/kubernetes.list
apt-get update -q
apt-get install -yq kubelet kubeadm kubectl
apt-mark hold kubelet kubeadm kubectl
systemctl enable kubelet

touch /var/lib/bench-node-ready
