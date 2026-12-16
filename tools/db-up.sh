#!/usr/bin/env bash
# Start a PostgreSQL or CockroachDB container for integration tests, and
# PgBouncer containers in front of PostgreSQL, and wait until each accepts
# connections over TCP; make quarry-postgres-up, quarry-cockroach-up and
# cookbook-postgres-up run it.
#
#   tools/db-up.sh --engine postgres|cockroachdb --name N --image I --port P --user U --ready-seconds S
#                  [--platform OS/ARCH] [--memory M] [--gc-ttl-seconds S]
#                  [--pgbouncer-image B --pgbouncer NAME:PORT:MODE ...]
#
# The server listens on 127.0.0.1:P. PostgreSQL has U as its user, password
# and database. CockroachDB runs one insecure node whose user is root, with
# U as its database, created once the node serves SQL, and diagnostics
# reporting off, so it makes no telemetry or cloud-metadata requests. The
# node is in the region local, so a test can create a multi-region database.
# --memory bounds the server container's memory (docker's --memory);
# CockroachDB sizes its cache and its SQL memory as a quarter of it each.
# Each --pgbouncer, PostgreSQL's alone, listens on 127.0.0.1:PORT in
# pool_mode MODE and serves every database of the server under its own
# name, as U; they reach the server over the docker network N-net, which
# is created when missing. Nothing is written to stdout, which the make
# targets leave to the exports they print.
# When a container stops while it starts, or is not ready S seconds after
# the run started it, the logs of the containers this run created are
# printed and they are removed, with the network if this run created it, so
# a rerun starts cleanly; so are an interrupted run's. Only a container this
# run created is ever removed: when docker refuses to create one, such as
# for a name already in use, the existing container is left as it is.
set -euo pipefail

usage() {
	echo "usage: $0 --engine postgres|cockroachdb --name N --image I --port P --user U --ready-seconds S [--platform OS/ARCH] [--memory M] [--gc-ttl-seconds S] [--pgbouncer-image B --pgbouncer NAME:PORT:MODE ...]" >&2
	exit 2
}

engine='' name='' image='' port='' user='' ready_seconds='' platform='' memory='' pgbouncer_image=''
gc_ttl_seconds=600
pgbouncers=()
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
	--gc-ttl-seconds) gc_ttl_seconds=$2 ;;
	--pgbouncer-image) pgbouncer_image=$2 ;;
	--pgbouncer) pgbouncers+=("$2") ;;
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
case $gc_ttl_seconds in
'' | *[!0-9]*) echo "$name: --gc-ttl-seconds must be a positive integer, got '$gc_ttl_seconds'" >&2 && exit 2 ;;
esac
if ! [ "$gc_ttl_seconds" -gt 0 ] 2>/dev/null || ! [ "$gc_ttl_seconds" -le 2147483647 ] 2>/dev/null; then
	echo "$name: --gc-ttl-seconds must be from 1 to 2147483647, got '$gc_ttl_seconds'" >&2
	exit 2
fi
# CockroachDB's database is named in SQL, unquoted.
case $engine:$user in
cockroachdb:*[!a-z0-9_]*) echo "$name: --user must be lower-case letters, digits and underscores, got '$user'" >&2 && exit 2 ;;
esac
for spec in "${pgbouncers[@]}"; do
	case $spec in
	?*:[0-9]*:session | ?*:[0-9]*:transaction | ?*:[0-9]*:statement) ;;
	*) echo "$name: --pgbouncer must be NAME:PORT:MODE with MODE session, transaction or statement, got '$spec'" >&2 && exit 2 ;;
	esac
done
[ ${#pgbouncers[@]} -eq 0 ] || [ -n "$pgbouncer_image" ] || usage
[ ${#pgbouncers[@]} -eq 0 ] || [ "$engine" = postgres ] || {
	echo "$name: --pgbouncer serves PostgreSQL alone" >&2
	exit 2
}

# docker writes a cidfile once it has created the container, so it names
# the container to remove even when docker run fails after creating it (a
# port already bound), and names none when docker created nothing.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# remove prints the log of each container this run created and removes it,
# and the network, if this run created it.
network=''
remove() {
	local cid id
	for cid in "$scratch"/*.cid; do
		[ -s "$cid" ] || continue
		id=$(<"$cid")
		rm -f "$cid"
		echo "--- $(basename "$cid" .cid) log" >&2
		docker logs "$id" >&2 || true
		echo "--- end of $(basename "$cid" .cid) log" >&2
		docker rm -f "$id" >/dev/null || true
	done
	[ -z "$network" ] || docker network rm "$network" >/dev/null || true
}
trap 'echo "$name: interrupted" >&2; remove; exit 130' INT TERM HUP

# start runs container $1 from the docker run arguments after its second,
# and waits until the readiness command its second names, run against it,
# passes.
start() {
	local container=$1 ready=$2
	shift 2
	local cid=$scratch/$container.cid
	if ! docker run -d --cidfile "$cid" --name "$container" "$@" >/dev/null; then
		echo "$container: docker run failed" >&2
		remove
		exit 1
	fi
	local id status deadline
	id=$(<"$cid")
	# From the start, not before the image was pulled.
	deadline=$((SECONDS + ready_seconds))
	while :; do
		status=$(docker inspect -f '{{.State.Status}} (exit code {{.State.ExitCode}})' "$id" 2>/dev/null) || status='gone'
		case $status in
		running\ *) ;;
		*)
			echo "$container: stopped while starting: $status" >&2
			remove
			exit 1
			;;
		esac
		if "$ready" "$id"; then
			return 0
		fi
		if [ "$SECONDS" -ge "$deadline" ]; then
			echo "$container: not ready after ${ready_seconds}s" >&2
			remove
			exit 1
		fi
		sleep 1
	done
}

# Each check reaches the server over TCP from inside its container.
# PostgreSQL's entrypoint initializes the database on a server that listens
# only on its socket, so its check passes only on the server it then starts.
postgres_ready() {
	docker exec "$1" pg_isready -q -t 1 -h 127.0.0.1 -U "$user" -d "$user"
}

# CockroachDB's passes once the node serves SQL and holds the database.
cockroachdb_ready() {
	docker exec "$1" cockroach sql --insecure --host=127.0.0.1:26257 \
		-e "CREATE DATABASE IF NOT EXISTS $user" >/dev/null 2>&1 || return 1
	# Dropped schemas retain descriptors until GC; repeated suites must not
	# accumulate four hours of them and exhaust the node's descriptor cap.
	docker exec "$1" cockroach sql --insecure --host=127.0.0.1:26257 \
		-e "ALTER DATABASE $user CONFIGURE ZONE USING gc.ttlseconds = $gc_ttl_seconds" >/dev/null 2>&1
}

# A query through PgBouncer passes once it reaches the server and logs in.
pgbouncer_ready() {
	docker exec -e "PGPASSWORD=$user" -e PGCONNECT_TIMEOUT=1 "$1" \
		psql -q -h 127.0.0.1 -U "$user" -d "$user" -c 'SELECT 1' >/dev/null 2>&1
}

run=()
[ -z "$platform" ] || run+=(--platform "$platform")
[ -z "$memory" ] || run+=(--memory "$memory")
case $engine in
postgres)
	run+=(-e "POSTGRES_USER=$user" -e "POSTGRES_PASSWORD=$user" -e "POSTGRES_DB=$user"
		-p "127.0.0.1:$port:5432" "$image")
	start "$name" postgres_ready "${run[@]}"
	;;
cockroachdb)
	# With diagnostics reporting on, the node's reporter and update checker
	# detect the cloud as it starts: GETs to the AWS and GCP metadata names
	# and to 169.254.169.254, which a runner that blocks link-local metadata
	# reports as dropped connections. Opting out at startup starts neither;
	# the cluster setting would only land after the probes.
	run+=(-e COCKROACH_SKIP_ENABLING_DIAGNOSTIC_REPORTING=true
		-p "127.0.0.1:$port:26257" "$image" start-single-node --insecure --locality=region=local --cache=.25 --max-sql-memory=.25)
	start "$name" cockroachdb_ready "${run[@]}"
	;;
esac
[ ${#pgbouncers[@]} -gt 0 ] || exit 0

if ! docker network inspect "$name-net" >/dev/null 2>&1; then
	docker network create "$name-net" >/dev/null
	network=$name-net
fi
docker network connect "$name-net" "$name"
for spec in "${pgbouncers[@]}"; do
	IFS=: read -r bouncer bouncer_port mode <<<"$spec"
	# Without DB_NAME the image's [databases] entry is "*": every database
	# a client names, on the server.
	start "$bouncer" pgbouncer_ready --network "$name-net" \
		-e "DB_HOST=$name" -e "DB_USER=$user" -e "DB_PASSWORD=$user" \
		-e AUTH_TYPE=scram-sha-256 -e "POOL_MODE=$mode" \
		-p "127.0.0.1:$bouncer_port:5432" "$pgbouncer_image"
done
