#!/usr/bin/env bash
# Test the webhook image from the current checkout in a local kind cluster, together with the
# official external-dns chart, against the real Domeneshop API.
#
#   dev/kind-test.sh up       build image, create kind cluster, install external-dns + webhook
#   dev/kind-test.sh create   create a Service whose annotations make external-dns create a record
#   dev/kind-test.sh update   change target and TTL on the Service (record should be updated in place)
#   dev/kind-test.sh check    list matching records via the Domeneshop API
#   dev/kind-test.sh delete   delete the Service (policy=sync should remove the record)
#   dev/kind-test.sh logs     follow external-dns + webhook logs
#   dev/kind-test.sh down     delete the kind cluster
#   dev/kind-test.sh all      up, create, check, update, check, delete, check
#
# Credentials come from dev/secret.env (gitignored, see dev/secret.env.example).
# Only records named $HOST_LABEL.$DOMAIN (default ed-kind-test) are touched; use a domain you can afford to test on.
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER="${CLUSTER:-edw-test}"
CHART_VERSION="${CHART_VERSION:-1.24.0}"   # appVersion 0.24.0
NS=external-dns
# Record name and targets under test. Defaults give an A record; for a CNAME use hostname targets:
#   HOST_LABEL=ed-cname-live-test TARGET=a.example.org TARGET2=b.example.org dev/kind-test.sh all
HOST_LABEL="${HOST_LABEL:-ed-kind-test}"
TARGET="${TARGET:-192.0.2.10}"     # TEST-NET-1, never routable
TARGET2="${TARGET2:-192.0.2.11}"
SECRET_FILE=dev/secret.env

# --- container runtime -------------------------------------------------------------------------
if command -v docker >/dev/null 2>&1; then
  RT=docker
  IMAGE_REPO=external-dns-domeneshop-webhook
elif command -v podman >/dev/null 2>&1; then
  RT=podman
  IMAGE_REPO=localhost/external-dns-domeneshop-webhook   # podman prefixes local images
  export KIND_EXPERIMENTAL_PROVIDER=podman
else
  echo "need docker or podman" >&2; exit 1
fi
IMAGE="$IMAGE_REPO:dev"

for t in kind kubectl helm; do
  command -v "$t" >/dev/null 2>&1 || { echo "missing tool: $t" >&2; exit 1; }
done

kc() { kubectl --context "kind-$CLUSTER" "$@"; }

# --- secrets -----------------------------------------------------------------------------------
load_secrets() {
  [ -f "$SECRET_FILE" ] || { echo "missing $SECRET_FILE (copy dev/secret.env.example)" >&2; exit 1; }
  # Refuse to continue if the file could end up in git.
  git check-ignore -q "$SECRET_FILE" || { echo "$SECRET_FILE is not gitignored, refusing to use it" >&2; exit 1; }
  set -a; . "./$SECRET_FILE"; set +a
  : "${TOKEN:?TOKEN not set in $SECRET_FILE}" "${SECRET:?SECRET not set in $SECRET_FILE}" "${DOMAIN:?DOMAIN not set in $SECRET_FILE}"
  [ "$DOMAIN" != "example.com" ] || { echo "set DOMAIN in $SECRET_FILE to a domain you own" >&2; exit 1; }
}

# --- commands ----------------------------------------------------------------------------------
cmd_up() {
  load_secrets

  echo ">> building $IMAGE (runs go test inside the build)"
  "$RT" build -t "$IMAGE" .

  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
    echo ">> kind cluster $CLUSTER exists, reusing"
  else
    kind create cluster --name "$CLUSTER"
  fi

  echo ">> loading image into kind"
  tar="$(mktemp -t edw-image.XXXXXX)"
  trap 'rm -f "$tar"' EXIT
  "$RT" save -o "$tar" "$IMAGE"
  kind load image-archive "$tar" --name "$CLUSTER"

  kc create namespace "$NS" --dry-run=client -o yaml | kc apply -f -
  # Secret is created from the shell environment; values never appear in argv of a visible log.
  kc -n "$NS" create secret generic external-dns-domeneshop-webhook \
    --from-literal=TOKEN="$TOKEN" --from-literal=SECRET="$SECRET" \
    --dry-run=client -o yaml | kc apply -f -

  helm repo add external-dns https://kubernetes-sigs.github.io/external-dns/ >/dev/null 2>&1 || true
  helm repo update external-dns >/dev/null
  helm upgrade --install external-dns external-dns/external-dns \
    --kube-context "kind-$CLUSTER" -n "$NS" --version "$CHART_VERSION" \
    -f dev/values-kind.yaml \
    --set "domainFilters={$DOMAIN}" \
    --set "provider.webhook.image.repository=$IMAGE_REPO" \
    --wait --timeout 3m
  # Same tag, new content: make sure the pod picks up a freshly loaded image.
  kc -n "$NS" rollout restart deployment/external-dns >/dev/null
  kc -n "$NS" rollout status deployment/external-dns --timeout=120s
  echo ">> up. Next: dev/kind-test.sh create"
}

cmd_create() {
  load_secrets
  kc apply -f - <<EOF
apiVersion: v1
kind: Service
metadata:
  name: $HOST_LABEL
  namespace: default
  annotations:
    external-dns.kubernetes.io/hostname: $HOST_LABEL.$DOMAIN
    external-dns.kubernetes.io/target: $TARGET
    external-dns.kubernetes.io/ttl: "300"
spec:
  ports:
    - port: 80
EOF
  echo ">> created Service; external-dns syncs every 30s. Then: dev/kind-test.sh check"
}

# List records for ed-kind-test.$DOMAIN straight from the Domeneshop API.
cmd_check() {
  load_secrets
  command -v jq >/dev/null 2>&1 || { echo "missing tool: jq" >&2; exit 1; }
  api="https://api.domeneshop.no/v0"
  id="$(curl -fsS -u "$TOKEN:$SECRET" "$api/domains" | jq -r --arg d "$DOMAIN" '.[]|select(.domain==$d)|.id')"
  [ -n "$id" ] || { echo "domain $DOMAIN not found for this API token" >&2; exit 1; }
  echo ">> records matching $HOST_LABEL or external-dns* on $DOMAIN:"
  curl -fsS -u "$TOKEN:$SECRET" "$api/domains/$id/dns" \
    | jq -r --arg h "$HOST_LABEL" '.[]|select(.host|test($h))|[.id,.type,.host,.data,.ttl]|@tsv'
}

# Change target and TTL; external-dns should update the existing record (new data, TTL 600).
cmd_update() {
  kc annotate service "$HOST_LABEL" -n default --overwrite \
    external-dns.kubernetes.io/target=$TARGET2 \
    external-dns.kubernetes.io/ttl=600
  echo ">> updated Service (target $TARGET2, ttl 600). After ~30-60s, dev/kind-test.sh check should show it"
}

cmd_delete() {
  kc delete service "$HOST_LABEL" -n default --ignore-not-found
  echo ">> deleted Service; policy=sync should remove the records within ~30-60s. Then: dev/kind-test.sh check"
}

cmd_logs() {
  kc -n "$NS" logs deployment/external-dns --all-containers --prefix -f --tail=100
}

cmd_down() {
  kind delete cluster --name "$CLUSTER"
}

cmd_all() {
  cmd_up; cmd_create
  echo ">> waiting 75s for sync"; sleep 75; cmd_check
  cmd_update
  echo ">> waiting 75s for update"; sleep 75; cmd_check
  cmd_delete
  echo ">> waiting 75s for cleanup"; sleep 75; cmd_check
  echo ">> done (cluster left running; dev/kind-test.sh down to remove it)"
}

case "${1:-}" in
  up|create|update|check|delete|logs|down|all) "cmd_$1" ;;
  *) sed -n '2,15p' "$0"; exit 1 ;;
esac
