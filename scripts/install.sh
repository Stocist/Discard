#!/usr/bin/env bash
# Discard — Ubuntu install script
# Installs dependencies, builds from source, sets up systemd service.
# Idempotent: safe to re-run.
set -euo pipefail

# ─── Colors ──────────────────────────────────────────────────────────────────

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
NC='\033[0m' # No Color

info()  { printf "${CYAN}[info]${NC}  %s\n" "$*"; }
ok()    { printf "${GREEN}[ok]${NC}    %s\n" "$*"; }
warn()  { printf "${YELLOW}[warn]${NC}  %s\n" "$*"; }
fail()  { printf "${RED}[error]${NC} %s\n" "$*"; exit 1; }

# ─── Pre-flight ──────────────────────────────────────────────────────────────

[[ $EUID -eq 0 ]] || fail "This script must be run as root (sudo)."

if [[ -f /etc/os-release ]]; then
    . /etc/os-release
    if [[ "${ID:-}" != "ubuntu" ]]; then
        warn "This script is designed for Ubuntu. Detected: ${PRETTY_NAME:-unknown}."
        warn "Proceeding anyway — some commands may differ."
    fi
else
    warn "Cannot detect OS. Proceeding anyway."
fi

INSTALL_DIR="/opt/discard"
UPLOAD_DIR="/var/discard/uploads"
DB_USER="discard"
DB_NAME="discard"
DB_PASS="${DISCARD_DB_PASS:-$(openssl rand -hex 16)}"
TURN_SECRET="${DISCARD_TURN_SECRET:-$(openssl rand -hex 32)}"
SERVICE_USER="discard"
PORT="${DISCARD_PORT:-4000}"

# ─── System packages ────────────────────────────────────────────────────────

info "Updating package lists..."
apt-get update -qq

info "Installing system dependencies..."
apt-get install -y -qq \
    webp \
    ffmpeg \
    ca-certificates \
    curl \
    git \
    gnupg \
    > /dev/null

ok "System packages installed."

# ─── yt-dlp ──────────────────────────────────────────────────────────────────

if command -v yt-dlp &>/dev/null; then
    ok "yt-dlp already installed."
else
    info "Installing yt-dlp..."
    curl -sL https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp \
        -o /usr/local/bin/yt-dlp
    chmod a+rx /usr/local/bin/yt-dlp
    ok "yt-dlp installed."
fi

# ─── Node.js (LTS via NodeSource) ───────────────────────────────────────────

if command -v node &>/dev/null && [[ "$(node -p 'process.versions.node.split(`.`)[0]')" == "24" ]]; then
    ok "Node.js already installed: $(node --version)"
else
    info "Installing Node.js 24 LTS..."
    curl -fsSL https://deb.nodesource.com/setup_24.x | bash -
    apt-get install -y -qq nodejs > /dev/null
    ok "Node.js installed: $(node --version)"
fi

if [[ "$(npm --version)" != "11.21.3" ]]; then
    info "Installing npm 11.21.3..."
    npm install --global npm@11.21.3 --silent
fi
ok "npm installed: $(npm --version)"

# ─── Go ──────────────────────────────────────────────────────────────────────

GO_VERSION="1.27.5"

case "$(dpkg --print-architecture)" in
    amd64)
        GO_ARCH="amd64"
        GO_SHA256="174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
        ;;
    arm64)
        GO_ARCH="arm64"
        GO_SHA256="6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"
        ;;
    *)
        fail "Unsupported architecture for Go: $(dpkg --print-architecture)"
        ;;
esac

if command -v go &>/dev/null && go version | grep -q "go${GO_VERSION}"; then
    ok "Go ${GO_VERSION} already installed."
else
    info "Installing Go ${GO_VERSION}..."
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${GO_ARCH}.tar.gz" -o /tmp/go.tar.gz
    printf '%s  %s\n' "${GO_SHA256}" /tmp/go.tar.gz | sha256sum --check --status \
        || fail "Go archive checksum verification failed."
    rm -rf /usr/local/go
    tar -C /usr/local -xzf /tmp/go.tar.gz
    rm /tmp/go.tar.gz

    # Ensure Go is on PATH for this script and future logins
    if ! grep -q '/usr/local/go/bin' /etc/profile.d/go.sh 2>/dev/null; then
        echo 'export PATH=$PATH:/usr/local/go/bin' > /etc/profile.d/go.sh
    fi
    export PATH=$PATH:/usr/local/go/bin
    ok "Go installed: $(go version)"
fi

# ─── PostgreSQL ──────────────────────────────────────────────────────────────

info "Installing PostgreSQL 17..."
install -d /usr/share/postgresql-common/pgdg
curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    | gpg --dearmor --yes -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.gpg
printf 'deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.gpg] https://apt.postgresql.org/pub/repos/apt %s-pgdg main\n' \
    "${VERSION_CODENAME:-jammy}" > /etc/apt/sources.list.d/pgdg.list
apt-get update -qq
apt-get install -y -qq postgresql-17 > /dev/null

info "Configuring PostgreSQL..."
systemctl enable --now postgresql > /dev/null 2>&1

# Create user and database (idempotent)
if sudo -u postgres psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='${DB_USER}'" | grep -q 1; then
    ok "Postgres user '${DB_USER}' already exists."
else
    # Let psql quote the raw value as a SQL literal without putting the
    # password in process arguments or interpolating it into SQL.
    DISCARD_DB_PASS="${DB_PASS}" sudo --preserve-env=DISCARD_DB_PASS -u postgres \
        psql -X -v ON_ERROR_STOP=1 -v role="${DB_USER}" > /dev/null <<'SQL'
\getenv password DISCARD_DB_PASS
CREATE USER :"role" WITH PASSWORD :'password';
SQL
    ok "Postgres user '${DB_USER}' created."
fi

if sudo -u postgres psql -tAc "SELECT 1 FROM pg_database WHERE datname='${DB_NAME}'" | grep -q 1; then
    ok "Database '${DB_NAME}' already exists."
else
    sudo -u postgres createdb "${DB_NAME}" -O "${DB_USER}"
    ok "Database '${DB_NAME}' created."
fi

# ─── System user ─────────────────────────────────────────────────────────────

if id "${SERVICE_USER}" &>/dev/null; then
    ok "System user '${SERVICE_USER}' already exists."
else
    useradd --system --shell /usr/sbin/nologin --home-dir "${INSTALL_DIR}" "${SERVICE_USER}"
    ok "System user '${SERVICE_USER}' created."
fi

# ─── Build from source ──────────────────────────────────────────────────────

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [[ ! -f "${REPO_DIR}/go.mod" ]]; then
    fail "Cannot find go.mod. Run this script from the Discard repo: scripts/install.sh"
fi

info "Building frontend..."
cd "${REPO_DIR}/web"
npm ci --silent
npm run build
ok "Frontend built."

info "Building Go binary..."
cd "${REPO_DIR}"
export PATH=$PATH:/usr/local/go/bin
CGO_ENABLED=0 go build -overlay web/.svelte-kit/go-overlay.json -o discard ./cmd/discard
ok "Binary built: ${REPO_DIR}/discard"

# ─── Install ─────────────────────────────────────────────────────────────────

info "Installing to ${INSTALL_DIR}..."
# systemd reads the environment file as root. The service only needs
# write access to uploads, never to the binary or its parent directory.
[[ ! -L "${INSTALL_DIR}" && ! -L "${UPLOAD_DIR}" ]] || fail "Refusing a symlinked install or upload directory."
install -d -o root -g root -m 0755 "${INSTALL_DIR}"
install -o root -g root -m 0755 "${REPO_DIR}/discard" "${INSTALL_DIR}/discard"
install -d -o "${SERVICE_USER}" -g "${SERVICE_USER}" -m 0750 "${UPLOAD_DIR}"
ok "Installed."

# ─── Environment file ───────────────────────────────────────────────────────

ENV_FILE="${INSTALL_DIR}/discard.env"

[[ ! -L "${ENV_FILE}" ]] || fail "Refusing a symlinked environment file."
if [[ -e "${ENV_FILE}" ]]; then
    [[ -f "${ENV_FILE}" && "$(stat -c %h "${ENV_FILE}")" == 1 ]] || fail "Expected a regular environment file with one link."
    chown root:root "${ENV_FILE}"
    chmod 600 "${ENV_FILE}"
    warn "Environment file already exists: ${ENV_FILE} (not overwriting)."
    info "Check that any custom password in DATABASE_URL is percent-encoded (see README)."
    if ! grep -q '^TURN_SECRET=' "${ENV_FILE}"; then
        printf '\nTURN_SECRET=%s\n' "${TURN_SECRET}" >> "${ENV_FILE}"
        ok "Added a persistent TURN secret to the existing environment file."
    fi
else
    # pgx consumes a URI here. Encode the password once, including literal
    # plus signs, percent signs and delimiters such as @ and #.
    DB_PASS_URL="$(printf '%s' "${DB_PASS}" | node -p "encodeURIComponent(require('node:fs').readFileSync(0, 'utf8')).replace(/'/g, '%27')")"
    install -o root -g root -m 0600 /dev/null "${ENV_FILE}"
    cat > "${ENV_FILE}" <<EOF
DATABASE_URL=postgres://${DB_USER}:${DB_PASS_URL}@localhost:5432/${DB_NAME}?sslmode=disable
UPLOAD_DIR=${UPLOAD_DIR}
PORT=${PORT}
TURN_SECRET=${TURN_SECRET}
EOF
    ok "Environment file written: ${ENV_FILE}"
fi

# ─── systemd service ────────────────────────────────────────────────────────

SERVICE_FILE="/etc/systemd/system/discard.service"

info "Writing systemd service..."
cat > "${SERVICE_FILE}" <<EOF
[Unit]
Description=Discard Chat Server
After=network.target postgresql.service
Requires=postgresql.service

[Service]
Type=simple
User=${SERVICE_USER}
UMask=0027
WorkingDirectory=${INSTALL_DIR}
EnvironmentFile=${ENV_FILE}
ExecStart=${INSTALL_DIR}/discard
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable discard > /dev/null 2>&1
ok "systemd service installed and enabled."

# ─── Done ────────────────────────────────────────────────────────────────────

echo ""
printf "${GREEN}════════════════════════════════════════════════════${NC}\n"
printf "${GREEN}  Discard installed successfully!${NC}\n"
printf "${GREEN}════════════════════════════════════════════════════${NC}\n"
echo ""
info "Start the service:    sudo systemctl start discard"
info "View logs:            sudo journalctl -u discard -f"
info "Config:               ${ENV_FILE}"
info "Uploads:              ${UPLOAD_DIR}"
echo ""
warn "Next steps:"
echo "  1. Edit ${ENV_FILE} if you need to change the database password or port."
echo "  2. Install Tailscale if not already installed:"
echo "       curl -fsSL https://tailscale.com/install.sh | sh"
echo "       sudo tailscale up"
echo "  3. Share your server node with friends via the Tailscale admin console."
echo "  4. Access Discard at http://<tailscale-ip>:${PORT}"
echo ""
echo "  For Docker deployment instead, see: docker compose up -d"
echo ""
