#!/system/bin/sh
# MODPATH comes from the Magisk installer environment; fall back to the
# script's own directory, then the working directory (ksud runs customize.sh
# with cwd = staging dir but a non-path $0).
if [ -z "${MODPATH:-}" ]; then
  MODPATH=${0%/*}
  [ -f "$MODPATH/module.prop" ] || MODPATH=$(pwd)
fi

chmod 0755 "$MODPATH/service.sh"
chmod 0755 "$MODPATH/bin"
chmod 0755 "$MODPATH/bin/ntfy-bridged"
mkdir -p "$MODPATH/certs"
chmod 0755 "$MODPATH/certs"
chmod 0644 "$MODPATH/certs/cacert.pem"
