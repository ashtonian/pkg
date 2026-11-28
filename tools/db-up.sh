#!/usr/bin/env bash
# Start a PostgreSQL or CockroachDB container for integration tests and wait
# until it accepts connections over TCP; make parse-postgres-up,
# parse-cockroach-up and cookbook-postgres-up run it.
#
#   tools/db-up.sh --engine postgres|cockroachdb --name N --image I --port P --user U --ready-seconds S
#                  [--platform OS/ARCH] [--memory M]
#
# The server listens on 127.0.0.1:P. PostgreSQL has U as its user, password
# and database. CockroachDB runs one insecure node whose user is root, with
# U as its database, created once the node serves SQL. --memory bounds the
# container's memory (docker's --memory); CockroachDB sizes its cache and
# its SQL memory as a quarter of it each. Nothing is written to stdout, which
# the make targets leave to the exports they print. When the container stops
# while it starts, or is not ready S seconds after it started, its log is
# printed and the container removed, so a rerun starts cleanly; so is an
# interrupted run's. Only a container this run created is ever removed: when
# docker refuses to create one, such as for a name already in use, the
# existing container is left as it is.
set -euo pipefail

usage() {
	echo "usage: $0 --engine postgres|cockroachdb --name N --image I --port P --user U --ready-seconds S [--platform OS/ARCH] [--memory M]" >&2
	exit 2
}

engine='' name='' image='' port='' user='' ready_seconds='' platform='' memory=''
while [ $# -gt 0 ]; do
	[ $# -ge 2 ] || usage
	case $1 in
	--engine) engine=$2 ;;
	--name) name=$2 ;;
	--image) image=$2 ;;
	--port) port=$2 ;;
	--user) user=$2 ;;
	--ready-seconds) ready_seconds=$2 ;;
	--platform) platform=$2 ;;
	--memory) memory=$2 ;;
	*) usage ;;
	esac
	shift 2
done
[ -n "$name" ] && [ -n "$image" ] && [ -n "$port" ] && [ -n "$user" ] || usage
case $engine in
postgres | cockroachdb) ;;
*) echo "$name: --engine must be postgres or cockroachdb, got '$engine'" >&2 && exit 2 ;;
esac
case $ready_seconds in
'' | *[!0-9]* | 0) echo "$name: --ready-seconds must be a positive integer, got '$ready_seconds'" >&2 && exit 2 ;;
esac
# CockroachDB's database is named in SQL, unquoted.
case $engine:$user in
cockroachdb:*[!a-z0-9_]*) echo "$name: --user must be lower-case letters, digits and underscores, got '$user'" >&2 && exit 2 ;;
esac

# docker writes the cidfile once it has created the container, so it names
# the container to remove even when docker run fails after creating it (a
# port already bound), and names none when docker created nothing.
scratch=$(mktemp -d)
cid=$scratch/cid
trap 'rm -rf "$scratch"' EXIT

# remove prints the log of the container this run created, if it created
# one, and removes it.
remove() {
	[ -s "$cid" ] || return 0
	local id
	id=$(<"$cid")
	rm -f "$cid"
	echo "--- $name log" >&2
	docker logs "$id" >&2 || true
	echo "--- end of $name log" >&2
	docker rm -f "$id" >/dev/null || true
}
trap 'echo "$name: interrupted" >&2; remove; exit 130' INT TERM HUP

run=(docker run -d --cidfile "$cid" --name "$name")
[ -z "$platform" ] || run+=(--platform "$platform")
[ -z "$memory" ] || run+=(--memory "$memory")
case $engine in
postgres)
	run+=(-e "POSTGRES_USER=$user" -e "POSTGRES_PASSWORD=$user" -e "POSTGRES_DB=$user"
		-p "127.0.0.1:$port:5432" "$image")
	;;
cockroachdb)
	run+=(-p "127.0.0.1:$port:26257" "$image" start-single-node --insecure --cache=.25 --max-sql-memory=.25)
	;;
esac
if ! "${run[@]}" >/dev/null; then
	echo "$name: docker run failed" >&2
	remove
	exit 1
fi
id=$(<"$cid")
# From the start, not before the image was pulled.
deadline=$((SECONDS + ready_seconds))

# ready checks the server over TCP from inside the container. PostgreSQL's
# entrypoint initializes the database on a server that listens only on its
# socket, so the check passes only on the server it then starts.
# CockroachDB's passes once the node serves SQL and holds the database.
ready() {
	case $engine in
	postgres) docker exec "$id" pg_isready -q -t 1 -h 127.0.0.1 -U "$user" -d "$user" ;;
	cockroachdb)
		docker exec "$id" cockroach sql --insecure --host=127.0.0.1:26257 \
			-e "CREATE DATABASE IF NOT EXISTS $user" >/dev/null 2>&1
		;;
	esac
}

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
	if ready; then
		exit 0
	fi
	if [ "$SECONDS" -ge "$deadline" ]; then
		echo "$name: not ready after ${ready_seconds}s" >&2
		remove
		exit 1
	fi
	sleep 1
done
