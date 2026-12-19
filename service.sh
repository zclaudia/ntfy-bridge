#!/system/bin/sh
MODDIR=${0%/*}
DATADIR=/data/local/ntfy-bridge
BINARY="$DATADIR/ntfy-bridged"
CACERT="$DATADIR/cacert.pem"

umask 077
mkdir -p "$DATADIR" || exit 1
[ ! -L "$DATADIR" ] && chmod 0700 "$DATADIR" || exit 1

while [ "$(getprop sys.boot_completed)" != "1" ]; do
  sleep 5
done
sleep 10

cp -f "$MODDIR/bin/ntfy-bridged" "$BINARY.new" && mv -f "$BINARY.new" "$BINARY" || exit 1
cp -f "$MODDIR/certs/cacert.pem" "$CACERT.new" && mv -f "$CACERT.new" "$CACERT" || exit 1
chmod 0755 "$BINARY"
chmod 0644 "$CACERT"

export SSL_CERT_FILE="$CACERT"

nohup "$BINARY" \
  -listen 127.0.0.1:9595 \
  -data "$DATADIR" \
  > "$DATADIR/daemon.log" 2>&1 &
