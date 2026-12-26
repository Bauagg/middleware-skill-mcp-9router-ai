# 8. Konfigurasi (`.env`)

- Nilai asli dan rahasia (password, key) **hanya** di `.env`. File ini tidak di-commit.
- `.env.example` hanya berisi contoh/placeholder dan di-commit sebagai panduan.
- Setiap variabel baru harus ditambahkan ke **kedua file** dengan komentar singkat berbahasa Indonesia.
- Durasi ditulis seperti `200ms`, `2s`, `45m`, `1h`, atau `2160h`.

## Aplikasi

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `APP_ENV` | `development` | `production` mematikan log berwarna di console |
| `GIN_MODE` | `debug` | `release` untuk produksi |
| `PORT` | `4000` | Port HTTP |
| `BASE_URL` | `http://localhost:4000` | Alamat publik server |
| `PATH_FILE_UPLOAD` | `skills` | Folder skill (dibuat otomatis) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LOG_DIR` | `logs` | Folder file log |

## Secret key (wajib)

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `JWT_SECRET` | - | **Wajib.** Kunci tanda tangan token login, minimal 32 karakter (`openssl rand -hex 32`). Mengganti nilainya membuat semua token lama tidak berlaku. |
| `JWT_ACCESS_TTL` | `15m` | Umur access token |
| `JWT_REFRESH_TTL` | `720h` | Umur refresh token (harus lebih lama dari access token) |
| `ADMIN_EMAIL`, `ADMIN_PASSWORD` | kosong | Akun admin (pemilik aplikasi) yang dibuat saat start. Lihat [Akun dan login](12-akun-dan-login.md). |
| `API_KEYS` | - | **Wajib.** Secret key aplikasi client, dikirim di header `X-API-Key`. Boleh lebih dari satu dipisah koma (satu per aplikasi, atau key lama + baru saat ganti key). Minimal 32 karakter (`openssl rand -hex 32`). Server tidak start bila kosong. |

## Database (wajib)

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `DB_HOST`, `DB_PORT` | `localhost`, `5432` | Alamat PostgreSQL (versi 13+ untuk `gen_random_uuid()`) |
| `DB_NAME`, `DB_USER`, `DB_PASSWORD` | - | Nama database, user, password |
| `DB_SSLMODE` | `disable` | |
| `DB_TIMEZONE` | `Asia/Jakarta` | |

## Redis (wajib)

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `REDIS_ADDR` | - | **Wajib.** Server berhenti bila kosong atau tidak terjangkau saat start |
| `REDIS_PASSWORD` | kosong | |
| `REDIS_DB` | `0` | |
| `REDIS_TIMEOUT` | `200ms` | Batas waktu tiap operasi. Pakai `2s` bila Redis jauh, misalnya Redis DEV di VPS dari komputer lokal |

## Pasang MCP dari GitHub

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `MCP_DOCKER_HOST` | kosong | Alamat Docker API. Kosong = fitur mati. Di docker-compose `tcp://docker-proxy:2375` |
| `MCP_DOCKER_NETWORK` | `middleware_mcp_net` | Network khusus container MCP |
| `MCP_REPOS_PATH` | `open_source_mcp` | Folder clone repo yang dianalisis |
| `MCP_RUNNER_IMAGE` | `middleware-mcp-runner:latest` | Image runner (dari `docker/mcp-runner`) |
| `MCP_RUNNER_PUBLISH_HOST` | kosong | Isi `127.0.0.1` bila middleware berjalan di luar Docker (laptop) |
| `MCP_RUNNER_MEMORY_MB` | `1024` | Batas memori per container |
| `MCP_RUNNER_CPUS` | `1` | Batas CPU per container |
| `MCP_RUNNER_START_TIMEOUT` | `10m` | Batas clone + install sampai server siap |

Juga butuh `MCP_TOKEN_KEY` (data rahasia disimpan terenkripsi). Lihat [Pasang MCP dari GitHub](13-pasang-mcp-dari-github.md).

## 9Router

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `ROUTER_ALLOW_PRIVATE_NETWORK` | `false` | Izinkan alamat 9Router (`X-Router-URL`) di jaringan internal: localhost, 10.x, 172.16-31.x, 192.168.x, 100.64.x, link-local. Biarkan `false` di server supaya alamat kiriman client tidak bisa menembus Redis/PostgreSQL/metadata cloud; `true` hanya untuk pengembangan lokal. |

Alamat, key, dan model 9Router **tidak** diatur di `.env`. Setiap user mengirim alamatnya di header `X-Router-URL`, key-nya di header `X-Router-Key` dan model di field `model`; pemilih cadangan, ekstraksi memori, dan eval memakai model yang sama, dan model gambar diambil otomatis dari akun user.


## Pemilihan skill

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `SKILL_MIN_SCORE` | `2.0` | Threshold skor BM25 |
| `SKILL_SWITCH_RATIO` | `1.5` | Skill aktif diganti bila skill lain skornya ≥ rasio ini × skor skill aktif |
| `SKILL_AMBIGUOUS_RATIO` | `0.8` | Skill lain dianggap bersaing bila skornya ≥ rasio ini × skor teratas |
| `SKILL_FALLBACK_ENABLED` | `true` | Pemilih cadangan saat skor ambigu. Memakai model dan key chat user. `false` = dimatikan |
| `SKILL_FALLBACK_TIMEOUT` | `5s` | |
| `SKILL_BUDGET_DEFAULT` | `3000` | Budget token skill (0 = tanpa batas) |
| `SKILL_BUDGETS` | kosong | `pola=token,...`, contoh `*mini*=800,*flash*=800` |
| `SKILL_SESSION_TTL` | `45m` | Masa berlaku skill aktif per percakapan |
| `SKILL_SELECTION_TTL` | `1h` | Masa berlaku cache hasil seleksi |
| `SKILL_WATCH_INTERVAL` | `5s` | Interval pemeriksaan folder skill (0 = watcher mati) |

## Embedding (opsional)

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `EMBEDDING_MODEL` | kosong | Kosong = embedding mati, seleksi memakai BM25 |
| `EMBEDDING_BASE_URL` | - | Wajib bila `EMBEDDING_MODEL` diisi. Contoh Ollama: `http://localhost:11434/v1` |
| `EMBEDDING_API_KEY` | kosong | Key layanan embedding (bila butuh) |
| `EMBEDDING_TIMEOUT` | `2s` | Batas embedding pesan per request |
| `SKILL_MIN_SIMILARITY` | `0.5` | Threshold kemiripan (-1..1) |
| `SKILL_SWITCH_MARGIN` | `0.05` | Selisih kemiripan untuk mengganti skill aktif |
| `SKILL_AMBIGUOUS_MARGIN` | `0.03` | Selisih kemiripan yang dianggap bersaing |

## Eval

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `EVAL_CONCURRENCY` | `3` | Soal yang diproses bersamaan |

## Memori

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `CONTEXT_PACK_MAX_TOKENS` | `800` | Batas token gabungan context pack aktif (0 = tanpa batas) |
| `MEMORY_MAX_NOTES` | `2` | Catatan maksimal per request (0 = penyisipan catatan mati) |
| `MEMORY_NOTE_MAX_TOKENS` | `150` | Batas token per catatan |
| `MEMORY_MIN_MATCH` | `2` | Kata pesan minimal yang harus ada di catatan |
| `MEMORY_LOOKUP_TIMEOUT` | `300ms` | Batas waktu pencarian catatan |
| `MEMORY_NOTE_TTL` | `2160h` (90 hari) | Masa berlaku sejak dikonfirmasi (0 = selamanya) |
| `MEMORY_EXTRACT_ENABLED` | `true` | Ekstraksi catatan otomatis memakai model dan key chat user. `false` = mati |
| `MEMORY_EXTRACT_TIMEOUT` | `60s` | Batas waktu satu ekstraksi |
| `MEMORY_EXTRACT_CONCURRENCY` | `2` | Ekstraksi yang boleh berjalan bersamaan |

## MCP

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `MCP_CONFIG_PATH` | `mcp.json` | File daftar server MCP. Tidak ada = MCP mati. |
| `LUMA_MCP_API_KEY` | (kosong) | Key user luma-mcp untuk server `luma` di `mcp.json`. Kosong = server itu dimatikan. |
| `MCP_TOKEN_KEY` | - | Kunci enkripsi token login (64 karakter hex, `openssl rand -hex 32`). **Wajib** bila ada server aktif. Jangan diganti setelah login. |
| `MCP_MAX_TOOLS` | `8` | Tool maksimal per request (0 = tool tidak dipakai di chat) |
| `MCP_TOOL_MIN_SCORE` | `1.0` | Skor BM25 minimal sebuah tool supaya dikirim |
| `MCP_MAX_STEPS` | `12` | Putaran panggil-tool maksimal per request |
| `MCP_MAX_TIME` | `55s` | Setelah selama ini model wajib menjawab dengan data yang sudah terkumpul (0 = tanpa batas). Akun AI user paling cepat berhenti setelah 2,5 menit, karena satu putarannya lebih lama |
| `MCP_TOOL_TIMEOUT` | `60s` | Batas waktu satu pemanggilan tool |
| `MCP_TOOL_RESULT_MAX_TOKENS` | `4000` | Batas token hasil satu tool yang diberikan ke model. Bisa diganti per server lewat `result_max_tokens` di `mcp.json` (Luma: 80000) |
| `MCP_TOOL_TOTAL_MAX_TOKENS` | `80000` | Batas token gabungan hasil semua tool per request; setelah habis model wajib menjawab (0 = tanpa batas) |
| `MCP_REFRESH_INTERVAL` | `30m` | Pengambilan ulang daftar tool (0 = hanya saat start dan login) |

`BASE_URL` juga dipakai MCP sebagai alamat balik login OAuth, jadi harus bisa dibuka dari browser.

## Gambar lewat chat

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `IMAGE_SIZE` | `1024x1024` | Ukuran gambar |
| `IMAGE_TIMEOUT` | `10m` | Batas waktu membuat satu gambar |
| `IMAGE_PATH` | `images` | Folder penyimpanan (dibuat otomatis; di Docker `/app/images`) |

## Docker (hanya dipakai `docker-compose.yml`)

| Variabel | Bawaan | Keterangan |
|---|---|---|
| `APP_PORT`, `IMAGE_TAG`, `CONTAINER_PREFIX`, `COMPOSE_PROJECT_NAME`, `MCP_CONTAINER_PREFIX` | ditulis CI/CD | Variabel compose di file `.env` folder VPS, ditulis otomatis saat deploy (lihat [CI/CD](14-ci-cd.md)). Rahasia aplikasi di `.env.docker`. |

Di dalam container, compose selalu memaksa `APP_ENV=production`, `GIN_MODE=release`, `PORT=4000`, `PATH_FILE_UPLOAD=/app/skills`, `LOG_DIR=/app/logs`, dan `MCP_CONFIG_PATH=/app/mcp.json` (file `mcp.json` di folder proyek dipasang read-only).

## Pilihan model saat ini

| Fungsi | Model |
|---|---|
| Pemilih cadangan, hakim eval, model eval, ekstraksi memori | `AI-Crypro` |
| Embedding | belum ada (9Router belum punya provider embedding) |

Jangan memakai model `kr/*`, karena saat ini selalu ditolak 9Router.

### Meneruskan header ke server MCP (`forward_headers`)

Server di `mcp.json` bisa meminta header dari request chat diteruskan apa adanya di setiap panggilan tool, mis. server
`luma`:

```json
"luma": {
  "url": "http://luma-mcp:8090/mcp",
  "headers": { "X-Api-Key": "${LUMA_MCP_API_KEY}" },
  "forward_headers": ["X-Luma-Context"]
}
```

`X-Luma-Context` dibuat dan ditandatangani backend Luma (usaha, environment, email user); middleware tidak membaca atau
mengubahnya, dan hanya luma-mcp yang bisa memeriksanya. Tool server itu hanya ditawarkan ke model pada chat yang membawa
semua header di `forward_headers`, jadi chat dari web middleware (tanpa konteks Luma) tidak melihatnya. Header yang
nilainya `${ENV}` kosong mematikan server itu.
