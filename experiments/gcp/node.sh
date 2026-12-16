#!/usr/bin/env bash
# GCE startup script for every benchmark VM. Runs at each boot and is idempotent,
# so a Spot worker that was stopped and started again rejoins on its own.
# Role comes from instance metadata: gen | cp | worker.
set -euo pipefail
md() { curl -sf -H 'Metadata-Flavor: Google' "http://metadata.google.internal/computeMetadata/v1/instance/attributes/$1" || true; }
ROLE=$(md bench-role)
K8S_MINOR=$(md k8s-minor); K8S_MINOR=${K8S_MINOR:-v1.37}
# c1-c5 got flannel v0.28.11 from releases/latest on 2026-12-08; pinned since
FLANNEL=$(md flannel-version); FLANNEL=${FLANNEL:-v0.28.11}
LOG=/var/log/bench-node.log
exec >>"$LOG" 2>&1
echo "== $(date -Is) role=$ROLE"
export DEBIAN_FRONTEND=noninteractive

base_k8s() {
  [ -f /var/lib/bench-base ] && return
  swapoff -a
  printf 'overlay\nbr_netfilter\n' >/etc/modules-load.d/k8s.conf
  modprobe overlay; modprobe br_netfilter
  printf 'net.bridge.bridge-nf-call-iptables=1\nnet.bridge.bridge-nf-call-ip6tables=1\nnet.ipv4.ip_forward=1\n' >/etc/sysctl.d/99-k8s.conf
  sysctl --system >/dev/null
  apt-get update -q
  apt-get install -yq containerd conntrack apt-transport-https ca-certificates curl gpg
  mkdir -p /etc/containerd
  containerd config default >/etc/containerd/config.toml
  sed -i 's/SystemdCgroup = false/SystemdCgroup = true/' /etc/containerd/config.toml
  systemctl restart containerd
  kube_apt kubelet kubeadm kubectl
  systemctl enable kubelet
  touch /var/lib/bench-base
}

# Debian's containerd looks for CNI plugins in /usr/lib/cni; kubernetes-cni and
# flannel install them in /opt/cni/bin. Checked every boot, so old nodes get it too.
cni_dir() {
  grep -q 'bin_dir = "/usr/lib/cni"' /etc/containerd/config.toml || return 0
  sed -i 's#bin_dir = "/usr/lib/cni"#bin_dir = "/opt/cni/bin"#' /etc/containerd/config.toml
  systemctl restart containerd
}

kube_apt() {
  mkdir -p /etc/apt/keyrings
  curl -fsSL "https://pkgs.k8s.io/core:/stable:/${K8S_MINOR}/deb/Release.key" | gpg --batch --yes --dearmor -o /etc/apt/keyrings/kubernetes.gpg
  echo "deb [signed-by=/etc/apt/keyrings/kubernetes.gpg] https://pkgs.k8s.io/core:/stable:/${K8S_MINOR}/deb/ /" >/etc/apt/sources.list.d/kubernetes.list
  apt-get update -q
  apt-get install -yq "$@"
  apt-mark hold "$@"
}

authorize_gen() {
  local pub; pub=$(md bench-ssh-pub)
  [ -n "$pub" ] || return 0
  install -d -m 700 /root/.ssh
  grep -qF "$pub" /root/.ssh/authorized_keys 2>/dev/null || echo "$pub" >>/root/.ssh/authorized_keys
  chmod 600 /root/.ssh/authorized_keys
}

case "$ROLE" in
cp)
  base_k8s; cni_dir; authorize_gen
  if [ ! -f /etc/kubernetes/admin.conf ]; then
    [[ $(md bench-token) =~ ^[a-z0-9]{6}\.[a-z0-9]{16}$ ]] || { echo "bad bench-token"; exit 1; }
    kubeadm init --token "$(md bench-token)" --token-ttl 0 --pod-network-cidr 10.244.0.0/16
    export KUBECONFIG=/etc/kubernetes/admin.conf
    kubectl apply -f "https://github.com/flannel-io/flannel/releases/download/${FLANNEL}/kube-flannel.yml"
  fi
  ;;
worker)
  base_k8s; cni_dir; authorize_gen
  if [ ! -f /etc/kubernetes/kubelet.conf ]; then
    CP=$(md bench-cp)
    until curl -sk "https://$CP:6443/healthz" >/dev/null; do sleep 5; done
    kubeadm join "$CP:6443" --token "$(md bench-token)" --discovery-token-unsafe-skip-ca-verification
  fi
  ;;
gen)
  if [ ! -f /var/lib/bench-base ]; then
    apt-get update -q
    apt-get install -yq docker.io python3 git curl gpg rsync jq
    kube_apt kubectl
    touch /var/lib/bench-base
  fi
  install -d -m 700 /root/.ssh
  md bench-ssh-key >/root/.ssh/id_ed25519; chmod 600 /root/.ssh/id_ed25519
  printf 'Host 10.*\n  StrictHostKeyChecking accept-new\n  User root\n' >/root/.ssh/config
  ;;
*) echo "unknown role '$ROLE'"; exit 1 ;;
esac
touch /var/lib/bench-ready
echo "== $(date -Is) ready"
