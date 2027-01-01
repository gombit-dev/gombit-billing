#!/usr/bin/env bash
# Compares the test migrations with the GORM models, using Atlas.
#
#   scripts/migrations.sh check        fail if the models need another migration
#   scripts/migrations.sh diff <name>  write that migration
#
# Atlas needs an empty PostgreSQL and MySQL database to work in:
#   ATLAS_POSTGRES_URL=postgres://user:pass@host:port/db?search_path=public&sslmode=disable
#   ATLAS_MYSQL_URL=mysql://user:pass@host:port/db
set -euo pipefail
cd "$(dirname "$0")/.."

mode="${1:-}" name="${2:-}"
if [[ "$mode" != check && ! ("$mode" == diff && -n "$name") ]]; then
  sed -n '4,5p' "$0" >&2
  exit 2
fi
: "${ATLAS_POSTGRES_URL:?set it to an empty database}" "${ATLAS_MYSQL_URL:?set it to an empty database}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
(cd internal/atlas && go build -o "$work/models" .)

status=0
for dialect in sqlite postgres mysql; do
  case "$dialect" in
  sqlite) dev="sqlite://file?mode=memory" ;;
  postgres) dev="$ATLAS_POSTGRES_URL" ;;
  mysql) dev="$ATLAS_MYSQL_URL" ;;
  esac
  dir="store/gormstore/testdata/migrations/$dialect"
  "$work/models" "$dialect" >"$work/$dialect.sql"
  if [[ "$mode" == diff ]]; then
    mkdir -p "$dir"
    atlas migrate diff "$name" --dir "file://$dir" --to "file://$work/$dialect.sql" --dev-url "$dev"
    continue
  fi
  atlas migrate validate --dir "file://$dir" --dev-url "$dev"
  drift="$(atlas schema diff --from "file://$dir" --to "file://$work/$dialect.sql" --dev-url "$dev")"
  if [[ "$drift" == *"Schemas are synced"* ]]; then
    echo "$dialect: migrations match the models"
  else
    printf '%s: the models need another migration:\n%s\n' "$dialect" "$drift" >&2
    status=1
  fi
done
exit "$status"
