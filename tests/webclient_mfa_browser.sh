#!/usr/bin/env bash
# Run only against the throwaway CI image, never an operator's deployment.
set -euo pipefail

# Test editor replacement and focus loss in Chromium before the real integration.
python tests/webclient_credentials_test.py

tmp=$(mktemp -d)
container=deskforge-webclient-ci
cleanup() {
  if [[ -f "$tmp/nginx.pid" ]]; then
    kill "$(cat "$tmp/nginx.pid")" 2>/dev/null || true
  fi
  docker rm -fv "$container" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
password=$(openssl rand -hex 12)
secret=$(openssl rand -hex 32)
jwt=$(openssl rand -hex 32)
if [[ -n "${GITHUB_ACTIONS:-}" ]]; then
  printf '::add-mask::%s\n' "$password" "$secret" "$jwt"
fi

start_container() {
  local -a policy_env=()
  if [[ "$1" == true ]]; then
    policy_env=(-e RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true)
  fi
  # No policy override models an existing deployment without the setting.
  # Fresh installer default is tested separately by install_test.sh.
  docker run --detach --name "$container" \
    "${policy_env[@]}" \
    -p 127.0.0.1:21114:21114 \
    -e RUSTDESK_API_APP_WEB_CLIENT=1 \
    -e DESKFORGE_WS_PROXY=1 \
    -e RUSTDESK_API_RUSTDESK_ID_SERVER=127.0.0.1:21116 \
    -e RUSTDESK_API_RUSTDESK_RELAY_SERVER=127.0.0.1:21117 \
    -e RUSTDESK_API_RUSTDESK_API_SERVER=http://127.0.0.1:21114 \
    -e SECRET_ENCRYPTION_KEY="$secret" \
    -e RUSTDESK_API_JWT_KEY="$jwt" deskforge:ci >/dev/null

  ready=0
  for attempt in $(seq 1 60); do
    if docker exec "$container" /usr/bin/healthcheck.sh >/dev/null 2>&1 &&
        curl -fsS http://127.0.0.1:21114/webclient/ >/dev/null; then
      ready=1
      break
    fi
    sleep 2
  done
  test "$ready" = 1

  # Verify the actual container startup log, without printing its contents.
  if [[ "$1" == true ]]; then
    docker logs "$container" 2>&1 | grep -F 'Administrator 2FA enforcement enabled' >/dev/null
  else
    docker logs "$container" 2>&1 | grep -F 'SECURITY WARNING: ADMINISTRATOR 2FA ENFORCEMENT IS DISABLED' >/dev/null
  fi

  # Use the supported local admin password reset command, with the same env as
  # the running API. The test verifies the resulting login, not just exit code.
  docker exec "$container" /command/s6-envdir /run/s6/container_environment \
    /app/apimain reset-admin-pwd "$password" >/dev/null 2>&1

}

start_container false

# A loopback-only reverse proxy exercises HTTPS/WSS without public DNS, ACME,
# external infrastructure or weakening the product TLS configuration.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -subj '/CN=localhost' -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1' \
  -keyout "$tmp/key.pem" -out "$tmp/cert.pem" >/dev/null 2>&1
cat > "$tmp/nginx.conf" <<'NGINX'
pid nginx.pid;
error_log stderr warn;
events {}
http {
  access_log off;
  client_body_temp_path client_body;
  proxy_temp_path proxy;
  fastcgi_temp_path fastcgi;
  uwsgi_temp_path uwsgi;
  scgi_temp_path scgi;
  map $http_upgrade $connection_upgrade { default upgrade; '' close; }
  server {
    listen 127.0.0.1:24443 ssl;
    ssl_certificate cert.pem;
    ssl_certificate_key key.pem;
    location / {
      proxy_pass http://127.0.0.1:21114;
      proxy_http_version 1.1;
      proxy_set_header Host $http_host;
      proxy_set_header X-Forwarded-Host $http_host;
      proxy_set_header X-Forwarded-Proto https;
      proxy_set_header Upgrade $http_upgrade;
      proxy_set_header Connection $connection_upgrade;
    }
  }
}
NGINX
nginx -e stderr -p "$tmp/" -c "$tmp/nginx.conf"
curl -kfsS https://127.0.0.1:24443/webclient/ >/dev/null

spki=$(openssl x509 -in "$tmp/cert.pem" -pubkey -noout | openssl pkey -pubin -outform DER | openssl dgst -sha256 -binary | openssl base64 -A)
DESKFORGE_TEST_CERT_SPKI="$spki" \
  DESKFORGE_TEST_URL=https://127.0.0.1:24443 \
  DESKFORGE_TEST_PASSWORD="$password" \
  python tests/webclient_mfa_browser.py

# Test mandatory enrollment in a fresh container using the same CI image and
# loopback HTTPS proxy. Keep the optional-MFA compatibility test above intact.
docker rm -fv "$container" >/dev/null
start_container true
DESKFORGE_TEST_CERT_SPKI="$spki" \
  DESKFORGE_TEST_URL=https://127.0.0.1:24443 \
  DESKFORGE_TEST_PASSWORD="$password" \
  python tests/admin_required_mfa_browser.py
