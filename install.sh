#!/bin/sh
# Installs CytoWeave on macOS or Linux:
#   curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/robert-mcdermott/cytoweave/main/install.sh | sh
set -eu
umask 022

REPOSITORY=${CYTOWEAVE_REPOSITORY:-robert-mcdermott/cytoweave}
VERSION=${CYTOWEAVE_VERSION:-latest}
INSTALL_DIR=${CYTOWEAVE_INSTALL_DIR:-}
TMP_DIR=""
DEST_TMP=""

info() {
  printf '==> %s\n' "$*"
}

warn() {
  printf 'Warning: %s\n' "$*" >&2
}

error() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'USAGE'
Install the latest CytoWeave release on macOS or Linux.

Usage:
  install.sh [--version VERSION] [--install-dir DIRECTORY]

Options:
  --version VERSION       Release to install, such as v0.1.0. Defaults to latest.
  --install-dir DIRECTORY Installation directory. Defaults to $HOME/.local/bin.
  -h, --help              Show this help.

Environment:
  CYTOWEAVE_VERSION     Same as --version.
  CYTOWEAVE_INSTALL_DIR Same as --install-dir.
  CYTOWEAVE_REPOSITORY  GitHub owner/repository. Defaults to the official repository.

The installer downloads the release binary for this computer and SHA256SUMS from
GitHub, verifies the SHA-256 checksum and the binary's version, and then installs
it as cytoweave. It does not use sudo, change PATH, or start CytoWeave.
USAGE
}

has_command() {
  command -v "$1" >/dev/null 2>&1
}

cleanup() {
  if [ -n "${DEST_TMP:-}" ] && [ -e "$DEST_TMP" ]; then
    rm -f "$DEST_TMP"
  fi
  if [ -n "${TMP_DIR:-}" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
  fi
}

trap cleanup 0
trap 'exit 1' HUP INT TERM

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || error "--version requires a value"
      VERSION=$2
      shift 2
      ;;
    --install-dir)
      [ "$#" -ge 2 ] || error "--install-dir requires a value"
      INSTALL_DIR=$2
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      error "unknown argument: $1"
      ;;
  esac
done

if [ -z "$INSTALL_DIR" ]; then
  [ -n "${HOME:-}" ] || error "HOME is not set; provide --install-dir"
  INSTALL_DIR="$HOME/.local/bin"
fi

case "$INSTALL_DIR" in
  /*) ;;
  *) error "installation directory must be an absolute path: $INSTALL_DIR" ;;
esac

case "$REPOSITORY" in
  */*/*|/*|*/|'') error "CYTOWEAVE_REPOSITORY must use owner/repository syntax" ;;
  */*) ;;
  *) error "CYTOWEAVE_REPOSITORY must use owner/repository syntax" ;;
esac
case "$REPOSITORY" in
  *[!0-9A-Za-z._/-]*) error "invalid CYTOWEAVE_REPOSITORY: $REPOSITORY" ;;
esac

has_command grep || error "grep is required"
if [ "$VERSION" != latest ]; then
  case "$VERSION" in
    [0-9]*) VERSION="v$VERSION" ;;
  esac
  printf '%s\n' "$VERSION" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$' ||
    error "invalid release version: $VERSION (expected a tag such as v0.1.0)"
fi

has_command curl || error "curl is required"
has_command uname || error "uname is required"
has_command awk || error "awk is required"
has_command mktemp || error "mktemp is required"

OS_NAME=$(uname -s)
ARCH_NAME=$(uname -m)

case "$OS_NAME" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) error "unsupported operating system: $OS_NAME (on Windows, use install.ps1)" ;;
esac

case "$ARCH_NAME" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) error "unsupported architecture: $ARCH_NAME" ;;
esac

ASSET="cytoweave-$os-$arch"
if [ "$VERSION" = latest ]; then
  DOWNLOAD_BASE="https://github.com/$REPOSITORY/releases/latest/download"
  VERSION_LABEL="latest release"
else
  DOWNLOAD_BASE="https://github.com/$REPOSITORY/releases/download/$VERSION"
  VERSION_LABEL=$VERSION
fi

TMP_DIR=$(mktemp -d 2>/dev/null || mktemp -d -t cytoweave-download) ||
  error "could not create a temporary directory"
BINARY_PATH="$TMP_DIR/$ASSET"
CHECKSUM_PATH="$TMP_DIR/SHA256SUMS"

download() {
  source_url=$1
  destination=$2
  curl \
    --proto '=https' \
    --proto-redir '=https' \
    --tlsv1.2 \
    --fail \
    --silent \
    --show-error \
    --location \
    --retry 3 \
    --connect-timeout 15 \
    --output "$destination" \
    "$source_url"
}

# Desktop integration is optional. Every downloaded resource is verified against
# the same release manifest as the executable; old releases still install.
download_launcher_asset() {
  asset_name=$1
  asset_path="$TMP_DIR/$asset_name"
  asset_hash=$(awk -v filename="$asset_name" '
    $2 == filename || $2 == "*" filename { count++; checksum = $1 }
    END { if (count != 1) exit 1; print checksum }
  ' "$CHECKSUM_PATH") || return 1
  [ "${#asset_hash}" -eq 64 ] || return 1
  case "$asset_hash" in *[!0-9A-Fa-f]*) return 1 ;; esac
  download "$DOWNLOAD_BASE/$asset_name" "$asset_path" || return 1
  if has_command sha256sum; then
    actual_hash=$(sha256sum "$asset_path" | awk '{ print $1 }')
  else
    actual_hash=$(shasum -a 256 "$asset_path" | awk '{ print $1 }')
  fi
  [ "$(printf '%s' "$asset_hash" | tr '[:upper:]' '[:lower:]')" = "$(printf '%s' "$actual_hash" | tr '[:upper:]' '[:lower:]')" ]
}

install_linux_launcher() {
  [ -n "${HOME:-}" ] || return 1
  data_home=${XDG_DATA_HOME:-"$HOME/.local/share"}
  case "$data_home" in /*) ;; *) data_home="$HOME/.local/share" ;; esac
  icon_dir="$data_home/icons/hicolor/256x256/apps"
  app_dir="$data_home/applications"
  # Newlines in filenames cannot be represented in a desktop entry safely.
  case "$DESTINATION" in *'
'*) return 1 ;; esac
  # The Exec value is quoted; backslashes must survive desktop-entry string
  # unescaping as well as command-line parsing. Double literal percent signs.
  desktop_exec=$(printf '%s' "$DESTINATION" | sed 's/\\/\\\\/g; s/["`$]/\\&/g; s/%/%%/g; s/\\/\\\\/g') || return 1
  download_launcher_asset cytoweave-icon.png || return 1
  mkdir -p "$icon_dir" "$app_dir" || return 1
  cp "$TMP_DIR/cytoweave-icon.png" "$icon_dir/cytoweave.png" || return 1
  cat > "$app_dir/com.github.cytoweave.desktop" <<EOF || return 1
[Desktop Entry]
Type=Application
Name=CytoWeave
Comment=Flow cytometry analysis
Exec="$desktop_exec" %F
Icon=cytoweave
Terminal=false
Categories=Science;Biology;
EOF
  info "Added CytoWeave to the application menu"
}

install_macos_launcher() {
  [ -n "${HOME:-}" ] && has_command ditto || return 1
  bundle_asset="cytoweave-darwin-$arch.app.zip"
  download_launcher_asset "$bundle_asset" || return 1
  apps="$HOME/Applications"
  mkdir -p "$apps" || return 1
  stage=$(mktemp -d "$apps/.cytoweave-app.XXXXXX") || return 1
  target="$apps/CytoWeave.app"
  if ! ditto -x -k "$TMP_DIR/$bundle_asset" "$stage" ||
     ! cmp -s "$stage/CytoWeave.app/Contents/MacOS/cytoweave" "$DESTINATION" ||
     [ ! -f "$stage/CytoWeave.app/Contents/Info.plist" ] ||
     [ ! -f "$stage/CytoWeave.app/Contents/Resources/CytoWeave.icns" ]; then
    rm -rf "$stage"
    return 1
  fi
  if [ -e "$target" ] || [ -L "$target" ]; then
    if ! mv "$target" "$stage/previous.app"; then
      rm -rf "$stage"
      return 1
    fi
  fi
  if ! mv "$stage/CytoWeave.app" "$target"; then
    if [ -e "$stage/previous.app" ] || [ -L "$stage/previous.app" ]; then
      mv "$stage/previous.app" "$target" || {
        warn "Previous application retained at $stage/previous.app"
        return 1
      }
    fi
    rm -rf "$stage"
    return 1
  fi
  rm -rf "$stage"
  info "Installed the graphical launcher at $target"
}

info "Installing CytoWeave $VERSION_LABEL for $OS_NAME/$ARCH_NAME"
info "Downloading $ASSET"
download "$DOWNLOAD_BASE/$ASSET" "$BINARY_PATH" || error "failed to download $ASSET"

info "Downloading SHA256SUMS"
download "$DOWNLOAD_BASE/SHA256SUMS" "$CHECKSUM_PATH" ||
  error "failed to download SHA256SUMS "

EXPECTED=$(
  awk -v filename="$ASSET" '
    $2 == filename || $2 == "*" filename {
      count++
      checksum = $1
    }
    END {
      if (count != 1) exit 1
      print checksum
    }
  ' "$CHECKSUM_PATH"
) || error "SHA256SUMS does not contain exactly one entry for $ASSET"

[ "${#EXPECTED}" -eq 64 ] || error "invalid SHA-256 value for $ASSET"
case "$EXPECTED" in
  *[!0-9A-Fa-f]*) error "invalid SHA-256 value for $ASSET" ;;
esac

if has_command sha256sum; then
  ACTUAL=$(sha256sum "$BINARY_PATH" | awk '{ print $1 }')
elif has_command shasum; then
  ACTUAL=$(shasum -a 256 "$BINARY_PATH" | awk '{ print $1 }')
else
  error "sha256sum or shasum is required"
fi

EXPECTED=$(printf '%s' "$EXPECTED" | tr '[:upper:]' '[:lower:]')
ACTUAL=$(printf '%s' "$ACTUAL" | tr '[:upper:]' '[:lower:]')
[ "$EXPECTED" = "$ACTUAL" ] || error "checksum verification failed for $ASSET (expected $EXPECTED, got $ACTUAL)"
info "Checksum verified"

if [ ! -d "$INSTALL_DIR" ]; then
  mkdir -p "$INSTALL_DIR" 2>/dev/null ||
    error "cannot create $INSTALL_DIR; choose a writable --install-dir"
fi
[ -w "$INSTALL_DIR" ] || error "cannot write to $INSTALL_DIR; choose a writable --install-dir"

DESTINATION="$INSTALL_DIR/cytoweave"
DEST_TMP=$(mktemp "$INSTALL_DIR/.cytoweave.staged.XXXXXX") ||
  error "failed to create a temporary file in $INSTALL_DIR"
cp "$BINARY_PATH" "$DEST_TMP" || error "failed to copy the binary into $INSTALL_DIR"
chmod 0755 "$DEST_TMP" || error "failed to make the installed binary executable"

INSTALLED_VERSION=$("$DEST_TMP" --version 2>/dev/null) ||
  error "the downloaded binary did not pass its version check"
case "$INSTALLED_VERSION" in
  "cytoweave "*) ;;
  *) error "the downloaded binary reports an unexpected version: $INSTALLED_VERSION" ;;
esac
if [ "$VERSION" != latest ] && [ "$INSTALLED_VERSION" != "cytoweave ${VERSION#v}" ]; then
  error "the downloaded binary reports an unexpected version: $INSTALLED_VERSION"
fi

mv -f "$DEST_TMP" "$DESTINATION" || error "failed to install $DESTINATION"
DEST_TMP=""

info "$INSTALLED_VERSION"
info "Installed at $DESTINATION"

case "$os" in
  linux) install_linux_launcher || warn "Desktop launcher unavailable; the CLI executable is installed." ;;
  darwin) install_macos_launcher || warn "macOS app launcher unavailable; the CLI executable is installed." ;;
esac

case ":${PATH:-}:" in
  *:"$INSTALL_DIR":*) RUN_COMMAND=cytoweave ;;
  *)
    warn "$INSTALL_DIR is not in PATH"
    warn "Add it to PATH, or run $DESTINATION directly"
    RUN_COMMAND=$DESTINATION
    ;;
esac

cat <<EOF

Start CytoWeave (it opens in your browser; press Ctrl+C to stop it):
  $RUN_COMMAND

Documentation: https://github.com/$REPOSITORY#readme
EOF
