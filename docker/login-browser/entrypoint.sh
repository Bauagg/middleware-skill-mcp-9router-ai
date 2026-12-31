#!/bin/sh
# Layar virtual -> VNC (hanya loopback) -> websockify untuk noVNC di FE.
# Chromium membuka DevTools di loopback :9222; socat meneruskannya ke :9333
# supaya bisa dijangkau middleware lewat jaringan Docker.
#
# ALLOW_HOST (diisi middleware saat membuat container login per user): DevTools
# (:9333) dan layar (:6090) hanya menerima koneksi dari alamat middleware di
# network browser login. Tanpa ini, user yang sedang login bisa membuka
# DevTools browser login user lain lewat alamat IP-nya dan mencuri sesinya.
# Kosong = tanpa pembatasan (browser bersama lama / laptop).
set -e
rm -f /tmp/.X99-lock /tmp/.X11-unix/X99

RANGE=""
if [ -n "${ALLOW_HOST:-}" ]; then
  ALLOW_IP=""
  for i in $(seq 1 20); do
    ALLOW_IP=$(getent ahostsv4 "$ALLOW_HOST" | awk 'NR==1{print $1}')
    [ -n "$ALLOW_IP" ] && break
    sleep 0.5
  done
  # gagal tertutup: tanpa alamat middleware, browser tidak dibuka sama sekali
  [ -n "$ALLOW_IP" ] || { echo "ALLOW_HOST $ALLOW_HOST tidak ditemukan" >&2; exit 1; }
  RANGE=",range=${ALLOW_IP}/32"
fi

# layar tegak seukuran HP: halaman login (Google, ChatGPT) responsif, jadi di
# layar sempit tampil versi mobile (satu kolom, kolom email/password dan tombol
# besar) yang jauh lebih jelas saat ditampilkan di FE. Sengaja tanpa memalsukan
# user agent: cukup lebarnya, supaya login tidak dicurigai situsnya.
# Ukuran ini harus sama dengan LOGIN_SCREEN di FE (LoginDialog.tsx).
SCREEN_W="${LOGIN_SCREEN_W:-540}"
SCREEN_H="${LOGIN_SCREEN_H:-960}"

Xvfb "$DISPLAY" -screen 0 "${SCREEN_W}x${SCREEN_H}x24" -nolisten tcp &
sleep 1
x11vnc -display "$DISPLAY" -localhost -nopw -forever -shared -rfbport 5900 -quiet -bg -o /tmp/x11vnc.log
websockify 127.0.0.1:6091 127.0.0.1:5900 >/tmp/websockify.log 2>&1 &
socat "TCP4-LISTEN:6090,fork,reuseaddr${RANGE}" TCP:127.0.0.1:6091 &
socat "TCP4-LISTEN:9333,fork,reuseaddr${RANGE}" TCP:127.0.0.1:9222 &

# --kiosk: jendela login tampil penuh tanpa bilah tab, bilah alamat, dan menu,
# jadi user tidak bisa membuka tab baru atau mengetik alamat lain (tab yang
# tetap terbuka lewat pintasan ditutup middleware). Popup dari halaman login
# (verifikasi Google) tetap bisa terbuka.
# profil sementara: setiap login memakai browser context terpisah yang
# langsung dibuang setelah sesinya diambil middleware (mode per user: seluruh
# container dihapus)
exec chromium \
  --kiosk \
  --disable-features=Translate,MediaRouter \
  --disable-session-crashed-bubble --noerrdialogs \
  --user-data-dir=/tmp/profile \
  --remote-debugging-port=9222 \
  --no-sandbox --no-first-run --no-default-browser-check \
  --disable-dev-shm-usage --disable-gpu \
  --disable-background-networking --disable-sync \
  --window-position=0,0 --window-size="${SCREEN_W},${SCREEN_H}" \
  about:blank
