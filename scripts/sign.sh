#!/bin/sh
# Signs a Windows program with osslsigncode, using the settings in signing.env.
# Usage: scripts/sign.sh dist/foldersync.exe
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
cfg="${SIGN_CONFIG:-$root/signing.env}"
name="$1"
file=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
if [ ! -f "$cfg" ]; then
  echo "signing: no signing.env found, $name stays unsigned"
  exit 0
fi
command -v osslsigncode >/dev/null || { echo "signing: install osslsigncode first"; exit 1; }
cd "$root"
. "$cfg"

set -- sign -h sha256 -n "${SIGN_NAME:-FolderSync}"
[ -n "$SIGN_URL" ] && set -- "$@" -i "$SIGN_URL"
if [ -n "$SIGN_PKCS11_MODULE" ]; then
  set -- "$@" -pkcs11module "$SIGN_PKCS11_MODULE" -key "$SIGN_PKCS11_KEY" -certs "$SIGN_CERT"
  [ -n "$SIGN_PKCS11_PIN_FILE" ] && set -- "$@" -readpass "$SIGN_PKCS11_PIN_FILE"
elif [ -n "$SIGN_PFX" ]; then
  set -- "$@" -pkcs12 "$SIGN_PFX"
  [ -n "$SIGN_PFX_PASSWORD_FILE" ] && set -- "$@" -readpass "$SIGN_PFX_PASSWORD_FILE"
elif [ -n "$SIGN_CERT" ] && [ -n "$SIGN_KEY" ]; then
  set -- "$@" -certs "$SIGN_CERT" -key "$SIGN_KEY"
else
  echo "signing: signing.env names no certificate"; exit 1
fi
rm -f "$file.signed"
if [ -n "$SIGN_TIMESTAMP_URL" ]; then
  if [ -n "$SIGN_PROXY" ]; then
    (osslsigncode "$@" -ts "$SIGN_TIMESTAMP_URL" -p "$SIGN_PROXY" -in "$file" -out "$file.signed") || true
  else
    (osslsigncode "$@" -ts "$SIGN_TIMESTAMP_URL" -in "$file" -out "$file.signed") || true
  fi
  if [ ! -s "$file.signed" ]; then
    rm -f "$file.signed"
    if [ "$SIGN_ALLOW_NO_TIMESTAMP" != "1" ]; then
      echo "signing: the timestamp server $SIGN_TIMESTAMP_URL did not answer; nothing was signed."
      echo "signing: set SIGN_ALLOW_NO_TIMESTAMP=1 in signing.env to sign without a timestamp."
      exit 1
    fi
    echo "signing: WARNING - no answer from $SIGN_TIMESTAMP_URL; signing WITHOUT a timestamp."
    echo "signing: add one later on Windows with: scripts\\sign.ps1 <file> -TimestampOnly"
  fi
fi
[ -s "$file.signed" ] || osslsigncode "$@" -in "$file" -out "$file.signed"
mv "$file.signed" "$file"
echo "signing: signed $name"
