#!/bin/sh
mkdir -p /var/lib/co /var/cache/co/src /var/cache/ccache /var/cache/pacman/pkg \
	/var/cache/co/go /var/cache/co/gocache /opt/cargo/bin /opt/rustup \
	/var/cache/co/snapshots/go/cache /var/cache/co/snapshots/go/mod \
	/var/cache/co/snapshots/target /var/cache/co/snapshots/locks \
	/var/cache/co/work
# Volumes are created by root. makepkg runs as builder, and a 1777 parent
# does not make a root-owned ccache/tmp or cargo registry writable.
# Snapshot directories are not chowned recursively: a laptop target snapshot is tens of gigabytes.
if id builder >/dev/null 2>&1; then
	# Non-recursive. chown -R walks the ccache and cargo volumes on every start.
	chown builder:builder /var/cache/ccache /opt/cargo /opt/rustup \
		/opt/cargo/registry /opt/cargo/git /opt/cargo/bin \
		/var/cache/co/go /var/cache/co/gocache
	chown builder:builder /var/cache/co/snapshots /var/cache/co/snapshots/go \
		/var/cache/co/snapshots/go/cache /var/cache/co/snapshots/go/mod \
		/var/cache/co/snapshots/target /var/cache/co/snapshots/locks \
		/var/cache/co/work
	# GnuPG no longer has a default keyserver. makepkg's recv-keys then
	# fails and the PKGBUILD signature check reports an unknown key.
	install -d -o builder -g builder /home/builder/.gnupg
	touch /home/builder/.gnupg/gpg.conf
	chown builder:builder /home/builder/.gnupg/gpg.conf
	grep -q '^keyserver ' /home/builder/.gnupg/gpg.conf || \
		printf 'keyserver hkps://keyserver.ubuntu.com\n' >> /home/builder/.gnupg/gpg.conf
fi
chmod 1777 /var/cache/co/src /var/cache/ccache /var/cache/co/go /var/cache/co/gocache \
	/var/cache/co/snapshots /var/cache/co/snapshots/go /var/cache/co/snapshots/go/cache \
	/var/cache/co/snapshots/go/mod /var/cache/co/snapshots/target \
	/var/cache/co/snapshots/locks /var/cache/co/work
# Keep the real makepkg across restarts. Only the first boot renames it.
if [ ! -x /usr/bin/makepkg.real ]; then
	mv /usr/bin/makepkg /usr/bin/makepkg.real
fi
cp /opt/co/makepkg-with-keys /usr/bin/makepkg
chmod 755 /usr/bin/makepkg
exec /usr/local/bin/co-queue
