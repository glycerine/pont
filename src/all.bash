#!/usr/bin/env bash
# Copyright 2009 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

set -e
if [ ! -f make.bash ]; then
	echo 'all.bash must be run from $GOROOT/src' 1>&2
	exit 1
fi

# Keep PWD consistent with the GOROOT inferred from the go executable.
# A symlinked checkout can otherwise make nested builds treat even unsafe
# as a package outside the standard library.
cd -P .

# Several tests build temporary modules with VCS stamping enabled. If the
# default temp directory contains a .git marker, cmd/go can pick up unrelated
# repository metadata. Honor an explicit TMPDIR outside that tree.
if [[ -z ${TMPDIR:-} && -e /tmp/.git ]]; then
	# Unix socket names include the full temporary directory. Prefer a
	# short path independent of checkout depth when one is available.
	ponttmpbase=/var/tmp
	if [[ ! -w $ponttmpbase || -e $ponttmpbase/.git ]]; then
		ponttmpbase=$(cd ../.. && pwd)
	fi
	ponttmp=$(mktemp -d "$ponttmpbase/pontbuild.XXXXXXXX")
	readonly ponttmp
	export TMPDIR="$ponttmp"
	cleanup_pont_tmp() {
		# Module cache directories created by dist tests can be read-only.
		find "$ponttmp" -type d -exec chmod u+w {} +
		rm -rf -- "$ponttmp"
	}
	trap cleanup_pont_tmp EXIT
fi

. ./make.bash "$@" --no-banner
bash run.bash "$@" --no-rebuild
../bin/go tool dist banner # print build info
