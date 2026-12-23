#!/usr/bin/env bash
# Start a server's container for integration tests and wait until it is ready;
# the make cookbook-*-up targets run it.
#
#   tools/service-up.sh --name N --image I --port HOST:CONTAINER \
#     --ready-seconds S [--env NAME=VALUE]... -- READY...
#
# The server listens on 127.0.0.1:HOST. It is ready once the command READY,
# run inside the container, succeeds. Nothing is written to stdout, which the
# make targets leave to the export they print.
# When the container stops while it starts, or is not ready S seconds after
# the run started it, its log is printed and it is removed, so a rerun starts
# cleanly; so is an interrupted run's. Only a container this run created is
# ever removed: when docker refuses to create one, such as for a name already
# in use, the existing container is left as it is.
set -euo pipefail

usage() {
	echo "usage: $0 --name N --image I --port HOST:CONTAINER --ready-seconds S [--env NAME=VALUE]... -- READY..." >&2
	exit 2
}

name='' image='' port='' ready_seconds=''
create=()
while [ $# -gt 0 ]; do
	if [ "$1" = -- ]; then
		shift
		break
	fi
	[ $# -ge 2 ] || usage
	case $1 in
	--name) name=$2 ;;
	--image) image=$2 ;;
	--port) port=$2 ;;
	--env) create+=(-e "$2") ;;
	--ready-seconds) ready_seconds=$2 ;;
	*) usage ;;
	esac
	shift 2
done
[ -n "$name" ] && [ -n "$image" ] && [ -n "$port" ] && [ $# -gt 0 ] || usage
case $ready_seconds in
'' | *[!0-9]* | 0) echo "$name: --ready-seconds must be a positive integer, got '$ready_seconds'" >&2 && exit 2 ;;
esac

# docker writes a cidfile once it has created the container, so it names
# the container to remove even when docker run fails after creating it (a
# port already bound), and names none when docker created nothing.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cid=$scratch/cid

# remove prints the log of the container this run created and removes it.
remove() {
	local id
	[ -s "$cid" ] || return 0
	id=$(<"$cid")
	rm -f "$cid"
	echo "--- $name log" >&2
	docker logs "$id" >&2 || true
	echo "--- end of $name log" >&2
	docker rm -f "$id" >/dev/null || true
}
trap 'echo "$name: interrupted" >&2; remove; exit 130' INT TERM HUP

# After the variables, so the array is never empty: bash 3.2 calls an empty
# one unset.
create+=(-p "127.0.0.1:$port" "$image")
if ! docker run -d --cidfile "$cid" --name "$name" "${create[@]}" >/dev/null; then
	echo "$name: docker run failed" >&2
	remove
	exit 1
fi
id=$(<"$cid")
# From the start, not before the image was pulled.
deadline=$((SECONDS + ready_seconds))
while :; do
	status=$(docker inspect -f '{{.State.Status}} (exit code {{.State.ExitCode}})' "$id" 2>/dev/null) || status='gone'
	case $status in
	running\ *) ;;
	*)
		echo "$name: stopped while starting: $status" >&2
		remove
		exit 1
		;;
	esac
	if docker exec "$id" "$@" >/dev/null 2>&1; then
		exit 0
	fi
	if [ "$SECONDS" -ge "$deadline" ]; then
		echo "$name: not ready after ${ready_seconds}s" >&2
		remove
		exit 1
	fi
	sleep 1
done
