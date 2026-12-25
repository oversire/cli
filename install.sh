#!/bin/sh
# Install the oversire CLI from the GitHub releases. On macOS, also install OverSire.app, the menu bar app.
#
#   curl -fsSL https://raw.githubusercontent.com/oversire/cli/main/install.sh | sh
#
# OVERSIRE_VERSION       the version to install, for example 0.3.81 (default: the latest release)
# OVERSIRE_INSTALL_DIR   the folder of the binary (default: ~/.local/bin)
# OVERSIRE_RELEASES_URL  the releases page (default: https://github.com/oversire/cli/releases)
# OVERSIRE_NO_APP=1      do not install OverSire.app
# OVERSIRE_APP_URL       the address of OverSire.zip (default: the latest release of oversire/oversire)
# OVERSIRE_APP_DIR       the folder of OverSire.app (default: /Applications, else ~/Applications)
set -eu

releases="${OVERSIRE_RELEASES_URL:-https://github.com/oversire/cli/releases}"
releases="${releases%/}"
dir="${OVERSIRE_INSTALL_DIR:-$HOME/.local/bin}"

fail() {
	echo "oversire install: $*" >&2
	exit 1
}

warn() {
	echo "oversire install: warning: $*" >&2
}

# install_app puts OverSire.app on a Mac that has none. An app that is there stays: it updates itself.
install_app() {
	if [ -n "${OVERSIRE_APP_DIR:-}" ]; then
		set -- "$OVERSIRE_APP_DIR"
	else
		set -- /Applications "$HOME/Applications"
	fi
	for d; do
		if [ -e "$d/OverSire.app" ]; then
			echo "$d/OverSire.app is there. It updates itself."
			return 0
		fi
	done
	url="${OVERSIRE_APP_URL:-https://github.com/oversire/oversire/releases/latest/download/OverSire.zip}"
	echo "Downloading OverSire.app."
	curl -fsSL -o "$tmp/OverSire.zip" "$url" || { warn "cannot download $url"; return 1; }
	ditto -x -k "$tmp/OverSire.zip" "$tmp/app" || { warn "cannot extract OverSire.zip"; return 1; }
	app="$tmp/app/OverSire.app"
	# The same requirement as the updater of the app.
	codesign --verify --deep --strict \
		-R='anchor apple generic and identifier "com.oversire.app" and certificate leaf[subject.OU] = "Q56WK6TB88"' \
		"$app" || { warn "the signature of OverSire.app is not correct"; return 1; }
	spctl --assess --type execute "$app" || { warn "macOS does not accept OverSire.app"; return 1; }
	for d; do
		if mkdir -p "$d" 2>/dev/null && mv "$app" "$d/OverSire.app" 2>/dev/null; then
			echo "Installed $d/OverSire.app."
			open "$d/OverSire.app" || warn "cannot open $d/OverSire.app"
			return 0
		fi
	done
	warn "cannot write OverSire.app"
	return 1
}

command -v curl >/dev/null 2>&1 || fail "curl is missing."
command -v tar >/dev/null 2>&1 || fail "tar is missing."

case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) fail "$(uname -s) is not supported. Download the archive from $releases" ;;
esac

case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) fail "the CPU $(uname -m) is not supported." ;;
esac
# A shell under Rosetta tells x86_64 on an Apple silicon Mac.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
	arch=arm64
fi

if [ -n "${OVERSIRE_VERSION:-}" ]; then
	tag="v${OVERSIRE_VERSION#v}"
else
	url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$releases/latest") || fail "cannot read the latest release from $releases/latest"
	tag="${url##*/}"
	case "$tag" in
	v[0-9]*) ;;
	*) fail "cannot find the tag of the latest release in $url" ;;
	esac
fi
version="${tag#v}"
archive="oversire_${version}_${os}_${arch}.tar.gz"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "Downloading oversire $version for $os/$arch."
curl -fsSL -o "$tmp/$archive" "$releases/download/$tag/$archive" || fail "cannot download $releases/download/$tag/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$releases/download/$tag/checksums.txt" || fail "cannot download the checksums of $tag"

want=$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "checksums.txt has no line for $archive"
if command -v shasum >/dev/null 2>&1; then
	got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
elif command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
	fail "shasum and sha256sum are missing, so the archive cannot be checked."
fi
[ "$got" = "$want" ] || fail "the checksum of $archive does not agree with checksums.txt. Nothing is installed."

mkdir -p "$tmp/x"
tar -xzf "$tmp/$archive" -C "$tmp/x" || fail "cannot extract $archive"
[ -f "$tmp/x/oversire" ] || fail "$archive has no file oversire"

mkdir -p "$dir" || fail "cannot make $dir"
# Replace through a rename, so that a running oversire keeps its old file.
cp "$tmp/x/oversire" "$dir/.oversire.new" || fail "cannot write to $dir"
chmod 0755 "$dir/.oversire.new"
mv -f "$dir/.oversire.new" "$dir/oversire" || fail "cannot write $dir/oversire"
echo "Installed oversire $version in $dir/oversire."

if [ "$os" = darwin ] && [ "${OVERSIRE_NO_APP:-}" != 1 ]; then
	echo
	install_app || warn "OverSire.app is not installed. The CLI is installed."
fi

case ":$PATH:" in
*":$dir:"*) ;;
*)
	echo
	echo "$dir is not in PATH. Add this line to your shell profile (for example ~/.zshrc):"
	echo "  export PATH=\"$dir:\$PATH\""
	;;
esac

echo
echo "Next step:"
echo "  On a machine with no daemon, pair the CLI with a daemon of your group: oversire client pair <host>"
echo "  Else, start the daemon on this machine: oversire daemon install"
echo
echo "Web UI, on the machine of the daemon: http://127.0.0.1:7690/ui/"
