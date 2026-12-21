#!/usr/bin/env bash
set -euo pipefail

# Local-only smoke test for the HTTP control plane. This uses in-memory state
# and a development bearer token; it does not start an agent worker or validate
# a production deployment.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${KAVACHFLOW_SMOKE_PORT:-18443}"
TMP_DIR="$(mktemp -d)"
PID=""
cleanup() {
  if [[ -n "$PID" ]]; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

command -v go >/dev/null
grep -q '^go 1\.26' "$ROOT/go.mod" || { echo "Go 1.26 or later is required" >&2; exit 1; }
command -v openssl >/dev/null
command -v curl >/dev/null
command -v python3 >/dev/null

openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -keyout "$TMP_DIR/key.pem" \
  -out "$TMP_DIR/cert.pem" \
  -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
  >/dev/null 2>&1

# Generate an ephemeral valid scrypt hash. The random plaintext is never
# printed or persisted, because the smoke test authenticates with the
# development-only bearer token below.
PASSWORD_HASH="$(python3 - <<'PY'
import base64
import hashlib
import secrets
password = secrets.token_urlsafe(32).encode()
salt = secrets.token_bytes(16)
derived = hashlib.scrypt(password, salt=salt, n=32768, r=8, p=1, dklen=32, maxmem=128 * 1024 * 1024)
encode = lambda value: base64.urlsafe_b64encode(value).decode().rstrip("=")
print(f"scrypt$32768$8$1${encode(salt)}${encode(derived)}")
PY
)"
OWNER_TOKEN="smoke-$(python3 -c 'import secrets; print(secrets.token_urlsafe(32))')"

(
  cd "$ROOT"
  go build -buildvcs=false -o "$TMP_DIR/kavachflow" ./cmd/kavachflow
)

KAVACHFLOW_ENV=development \
KAVACHFLOW_BIND_ADDR=127.0.0.1 \
KAVACHFLOW_PORT="$PORT" \
KAVACHFLOW_OWNER_USERNAME=smoke-owner \
KAVACHFLOW_OWNER_PASSWORD_HASH="$PASSWORD_HASH" \
KAVACHFLOW_OWNER_TOKEN="$OWNER_TOKEN" \
KAVACHFLOW_PUBLIC_ORIGIN="https://localhost:$PORT" \
KAVACHFLOW_TLS_CERT_FILE="$TMP_DIR/cert.pem" \
KAVACHFLOW_TLS_KEY_FILE="$TMP_DIR/key.pem" \
  "$TMP_DIR/kavachflow" >"$TMP_DIR/server.log" 2>&1 &
PID=$!

ready=0
for _ in $(seq 1 40); do
  if curl --silent --show-error --insecure "https://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 0.25
done
if [[ "$ready" != 1 ]]; then
  cat "$TMP_DIR/server.log" >&2
  echo "KavachFlow did not become ready on port $PORT" >&2
  exit 1
fi

curl --fail --silent --show-error --insecure \
  "https://127.0.0.1:$PORT/" -o "$TMP_DIR/dashboard.html"
grep -q 'KavachFlow' "$TMP_DIR/dashboard.html"

TASK_JSON="$(curl --fail --silent --show-error --insecure \
  -X POST "https://127.0.0.1:$PORT/api/tasks" \
  -H "Authorization: Bearer $OWNER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"objective":"Verify the local KavachFlow control-plane smoke test","acceptance_criteria":["The task is created through the owner API","The task is visible in the task list"]}')"
TASK_ID="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])' <<<"$TASK_JSON")"
TASKS_JSON="$(curl --fail --silent --show-error --insecure \
  "https://127.0.0.1:$PORT/api/tasks" \
  -H "Authorization: Bearer $OWNER_TOKEN")"
python3 - "$TASKS_JSON" "$TASK_ID" <<'PY'
import json, sys
items = json.loads(sys.argv[1])
task_id = sys.argv[2]
assert any(item.get("id") == task_id for item in items), "created task missing from task list"
print(f"PASS: owner API created and listed task {task_id}")
PY

echo "PASS: dashboard served over local HTTPS"
echo "PASS: health endpoint responded"
echo "NOTE: this is an in-memory API smoke test; no worker/model or production infrastructure was exercised."
