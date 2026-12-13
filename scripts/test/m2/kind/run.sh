#!/bin/sh
set -eu
umask 077

# This script runs only inside the privileged, disposable driver.
case "$(cat /proc/self/cgroup)" in
  0::/) ;;
  *) echo "kind driver requires a private cgroup v2 namespace" >&2; exit 1 ;;
esac
if [ -S /var/run/docker.sock ] || [ -S /run/docker.sock ]; then
  echo "kind driver refuses an existing engine socket" >&2
  exit 1
fi

state=$(mktemp -d /tmp/fxm2k-kind.XXXXXXXX)
cluster=fxm2k-kind
engine_pid=
engine_data=
export DOCKER_HOST="unix://$state/engine.sock"
export DOCKER_CONFIG="$state/docker-client"
export KIND_EXPERIMENTAL_PROVIDER=docker
export KIND_EXPERIMENTAL_DOCKER_NETWORK=fxm2k-kind
export FXM2K_TEST_STATE="$state"
export KUBECONFIG="$state/admin.yaml"
export PATH="$state:$PATH"
unset DOCKER_CONTEXT DOCKER_TLS DOCKER_TLS_VERIFY DOCKER_CERT_PATH
mkdir "$DOCKER_CONFIG"

cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ -n "$engine_pid" ]; then
    if docker info >/dev/null 2>&1; then
      kind delete cluster --name "$cluster" >/dev/null 2>&1 || result=1
      if docker network inspect "$KIND_EXPERIMENTAL_DOCKER_NETWORK" >/dev/null 2>&1; then
        docker network rm "$KIND_EXPERIMENTAL_DOCKER_NETWORK" >/dev/null 2>&1 || result=1
      fi
    fi
    kill "$engine_pid" 2>/dev/null || :
    wait "$engine_pid" 2>/dev/null || :
  fi
  if [ -n "$engine_data" ]; then
    rm -rf -- "$engine_data"
  fi
  rm -rf -- "$state"
  exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# An empty cgroup root allows delegation to systemd inside the kind node.
cgroup=/sys/fs/cgroup
mkdir "$cgroup/fxm2k-driver"
while IFS= read -r pid; do
  printf '%s\n' "$pid" > "$cgroup/fxm2k-driver/cgroup.procs"
done < "$cgroup/cgroup.procs"
# The kernel exposes controller names as whitespace-delimited words.
# shellcheck disable=SC2013
for controller in $(cat "$cgroup/cgroup.controllers"); do
  printf '+%s\n' "$controller" > "$cgroup/cgroup.subtree_control"
done

engine_data=$(mktemp -d /var/lib/docker/fxm2k-kind.XXXXXXXX)
dockerd --host "$DOCKER_HOST" --data-root "$engine_data" \
  --exec-root "$state/exec" --pidfile "$state/engine.pid" \
  --storage-driver overlay2 > "$state/engine.log" 2>&1 &
engine_pid=$!
attempt=0
until docker info >/dev/null 2>&1; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 60 ] || ! kill -0 "$engine_pid" 2>/dev/null; then
    echo "private kind engine did not start" >&2
    exit 1
  fi
  sleep 1
done
docker version --format 'Nested engine {{.Server.Version}}'

load_pinned() {
  archive=$1
  upstream=$2
  manifest=$3
  config=$4
  alias=$5
  if [ -f "$archive" ]; then
    docker image load -i "$archive" >/dev/null
    image_id=$manifest
    if ! docker image inspect "$image_id" >/dev/null 2>&1; then
      # Legacy image storage loads the same image under the config digest.
      image_id=$config
    fi
  else
    docker image pull --platform linux/amd64 "$upstream" >/dev/null
    image_id=$upstream
  fi
  actual=$(docker image inspect --platform linux/amd64 --format '{{.Architecture}} {{.Id}}' "$image_id")
  case "$actual" in
    "amd64 $manifest"|"amd64 $config") docker image tag "$image_id" "$alias" ;;
    *) echo "kind input digest did not match the pinned image" >&2; exit 1 ;;
  esac
}

load_pinned /fxm2k-input/node.tar \
  kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5 \
  sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6 \
  sha256:24f646398ba8fe575fbdcf6f48831e3a88d0853da8ecc9d2774168070e5a3bea fxm2k-node:v1.37.0
load_pinned /fxm2k-input/fixture.tar \
  busybox:1.38.0-glibc@sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4 \
  sha256:f97baa533a26513c453a362be331a43eb60214302f449c16571b23cea141dce4 \
  sha256:aaef90e065235eb0b2d9938be85d1b81add2902cf89affe2cdfa19be33476ac0 fxm2k-fixture:1.38.0-glibc

cat > "$state/cluster.yaml" <<'KIND_CONFIG'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  apiServerAddress: 127.0.0.1
nodes:
  - role: control-plane
KIND_CONFIG

kind create cluster --name "$cluster" --image fxm2k-node:v1.37.0 \
  --config "$state/cluster.yaml" --kubeconfig "$KUBECONFIG" --wait 120s
docker cp "$cluster-control-plane:/usr/bin/kubectl" "$state/kubectl"
kind load docker-image fxm2k-fixture:1.38.0-glibc --name "$cluster"

cp scripts/test/m2/kind/rbac.yaml "$state/rbac.yaml"
kubectl apply -f "$state/rbac.yaml"
kubectl apply -f scripts/test/m2/kind/fixture.yaml
kubectl -n fxm2k-allowed wait --for=condition=Ready pod/workload --timeout=90s
kubectl version
kubectl config view --raw --minify -o 'jsonpath={.clusters[0].cluster.server}' > "$state/endpoint"
kubectl config view --raw --minify -o 'jsonpath={.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$state/ca.pem"
kubectl get namespace fxm2k-allowed -o 'jsonpath={.metadata.uid}' > "$state/namespace-uid"
kubectl -n fxm2k-allowed get serviceaccount reader -o 'jsonpath={.metadata.uid}' > "$state/reader-uid"
kubectl -n fxm2k-allowed get pod workload -o 'jsonpath={.metadata.uid}' > "$state/pod-uid"
kubectl -n fxm2k-allowed create token reader --duration=10m \
  --audience=https://kubernetes.default.svc.cluster.local > "$state/reader-token"
kubectl -n fxm2k-allowed create token reader --duration=10m \
  --audience=https://fxm2k-kind-wrong.example.invalid > "$state/wrong-token"

fxm2k-kind-tests -test.v -test.timeout=15m -test.run='^TestM2Kind'
