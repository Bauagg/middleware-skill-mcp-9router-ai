# 14. CI/CD (GitHub Actions → VPS)

Dua workflow, polanya sama dengan repo lain di VPS yang sama (backend Rust, API Python):

| | **Dev** — `.github/workflows/dev_go.yml` | **Prod** — `.github/workflows/prod_go.yml` |
|---|---|---|
| Pemicu deploy | push / merge ke `main` | push tag `vX.Y.Z` yang commit-nya ada di branch `production` |
| Pemicu cek saja | pull request ke `main` | pull request ke `production` |
| Tag image | `dev` + `sha-xxxxxxx` | `vX.Y.Z` (tanpa `latest`) |
| Folder di VPS | secret `DEV_VPS_APP_DIR` (mis. `/root/app/middleware-skill-ai-dev`) | secret `PROD_VPS_APP_DIR` (mis. `/root/app/middleware-skill-ai-prod`) |
| Domain (backend; frontend: middleware-ai-dev / middleware-ai) | `middleware-ai-be-dev.athenastudio.my.id` | `middleware-ai-be.athenastudio.my.id` |
| Container | `middleware-skill-ai-dev` (+ `-searxng`, `-docker-proxy`; browser login `-login-<id>` hanya selama ada yang login) | `middleware-skill-ai` (+ sama) |
| Port di VPS (127.0.0.1) | `4100` | `4000` |
| Awalan container MCP dari GitHub | `mcpx-dev-` | `mcpx-` |
| Setelah deploy | cek `/health` | cek `/health`, lalu GitHub Release |

Perubahan `docs/` atau file `.md` saja tidak memicu deploy dev.

## Yang dikerjakan setiap run

1. **CI:** `gofmt`, `go vet ./...`, `go build`. Gagal = tidak ada yang di-push/deploy.
2. **Image** (3 sekaligus) ke GHCR, memakai `GITHUB_TOKEN` bawaan:
   - `ghcr.io/bauagg/middleware-skill-ai` (aplikasi Go)
   - `ghcr.io/bauagg/middleware-skill-ai-login-browser` (browser login akun AI)
   - `ghcr.io/bauagg/middleware-skill-ai-mcp-runner` (runner MCP dari GitHub)
3. **Deploy lewat SSH:**
   - mengirim `docker-compose.yml`, `mcp.json`, `searxng/settings.yml` ke folder VPS;
   - menulis file `.env` (variabel compose: nama project, tag image, nama container, port, awalan MCP, `SEARXNG_SECRET` yang disalin dari `.env.docker`);
   - membuat network `proxy-net` dan `data-net` bila belum ada;
   - `docker compose pull` → `docker compose up -d --no-build --remove-orphans`;
   - menunggu `http://127.0.0.1:<port>/health` sampai 5 menit (migrasi database saat start). Gagal = run merah dan 80 baris log terakhir ditampilkan.

Rahasia aplikasi **tidak pernah** ada di GitHub: semuanya di `.env.docker` di VPS.

## Persiapan sekali saja

### 1. Secret GitHub

Repo → **Settings → Secrets and variables → Actions → New repository secret**. Nilai SSH sama dengan repo lain di VPS ini:

| Secret | Isi |
|---|---|
| `DEV_VPS_HOST` | IP / hostname VPS |
| `DEV_VPS_USER` | user SSH (mis. `root`) |
| `DEV_VPS_SSH_KEY` | private key SSH, termasuk baris `-----BEGIN/END ...-----` |
| `DEV_VPS_PORT` | port SSH (opsional, bawaan 22) |
| `DEV_VPS_APP_DIR` | `/root/app/middleware-skill-ai-dev` |
| `PROD_VPS_APP_DIR` | `/root/app/middleware-skill-ai-prod` |

Bila belum ada key deploy di VPS:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/github_deploy -N ""
cat ~/.ssh/github_deploy.pub >> ~/.ssh/authorized_keys
cat ~/.ssh/github_deploy          # isi ini ke secret DEV_VPS_SSH_KEY
```

Opsional: **Settings → Environments → production → Required reviewers** supaya deploy prod menunggu persetujuan.

### 2. Branch `production`

```bash
git checkout -b production && git push -u origin production
```

### 3. Folder dan `.env.docker` di VPS

```bash
mkdir -p /root/app/middleware-skill-ai-dev /root/app/middleware-skill-ai-prod
# salin .env.example dari repo menjadi .env.docker di masing-masing folder, lalu isi
```

Yang **wajib berbeda** antara dev dan prod di `.env.docker`:

| Variabel | Catatan |
|---|---|
| `BASE_URL` | `https://middleware-ai-be.athenastudio.my.id` (prod), `https://middleware-ai-be-dev.athenastudio.my.id` (dev). Dipakai untuk link gambar, login MCP, dan form data rahasia. |
| `DB_NAME` | database terpisah, mis. `middleware_skill_ai` (prod) dan `middleware_skill_ai_dev` (dev) |
| `REDIS_DB` | nomor DB Redis berbeda (mis. prod `0`, dev `1`), atau Redis terpisah |
| `API_KEYS`, `JWT_SECRET`, `MCP_TOKEN_KEY`, `SEARXNG_SECRET` | buat baru per environment: `openssl rand -hex 32` |

Lainnya:
- `DB_HOST` / `REDIS_ADDR`: nama container Postgres/Redis di network `data-net` (middleware ikut tersambung), atau `host.docker.internal` bila port-nya dibuka di host VPS.
- `ROUTER_ALLOW_PRIVATE_NETWORK=false` di VPS.
- `APP_ENV`, `PORT`, `MCP_DOCKER_HOST`, `MCP_DOCKER_NETWORK`, `MCP_RUNNER_IMAGE`, `WEB_SEARCH_URL`, dan path folder **tidak perlu** diisi: sudah ditetapkan `docker-compose.yml`.
- `chmod 600 .env.docker`.

### 4. Domain di Nginx Proxy Manager

DNS: buat record `A` `middleware-ai-be.athenastudio.my.id` (dan `middleware-ai-be-dev.athenastudio.my.id`) ke IP VPS.

Di Nginx Proxy Manager → **Proxy Hosts → Add Proxy Host**:

| Isian | Prod | Dev |
|---|---|---|
| Domain Names | `middleware-ai-be.athenastudio.my.id` | `middleware-ai-be-dev.athenastudio.my.id` |
| Forward Hostname | `middleware-skill-ai` | `middleware-skill-ai-dev` |
| Forward Port | `4000` | `4000` |
| Websockets Support | **ON** (layar login akun AI lewat noVNC) | **ON** |
| SSL | Let's Encrypt, Force SSL | sama |

Tab **Advanced**, supaya chat streaming tidak tertahan dan upload besar tidak ditolak:

```nginx
proxy_buffering off;
proxy_read_timeout 600s;
proxy_send_timeout 600s;
client_max_body_size 25m;
```

Nginx Proxy Manager menjangkau container lewat network `proxy-net` (middleware ikut tersambung), jadi port `4000`/`4100` di `127.0.0.1` hanya untuk cek kesehatan.

## Rilis prod

```bash
# setelah PR main -> production di-merge
git checkout production && git pull
git tag v1.0.0 && git push origin v1.0.0
```

**Rollback:** jalankan ulang workflow tag lama (Actions → Prod - Go CI/CD → run tag itu → Re-run all jobs), atau di VPS ubah `IMAGE_TAG` di `.env` folder prod ke versi lama lalu `docker compose up -d --no-build`.

## Perintah berguna di VPS

```bash
cd /root/app/middleware-skill-ai-prod
docker compose ps
docker compose logs -f middleware
docker compose restart middleware
docker ps --filter label=managed-by=middleware-skill-ai     # container MCP dari GitHub
```

## Laptop

Middleware lewat `go run`, browser login dan SearXNG di Docker (port dibuka di `127.0.0.1`):

```bash
docker network create proxy-net && docker network create data-net   # sekali saja
docker compose -f docker-compose.yml -f docker-compose.local.yml up -d --build login-browser searxng
```

`docker-compose.local.yml` tidak dipakai di VPS: di sana dev dan prod akan berebut port yang sama.
