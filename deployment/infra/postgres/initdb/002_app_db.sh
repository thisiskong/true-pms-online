#!/bin/sh
# Database for the app's own data (worklists): pms_app, owned by the login role pms_app.
# Kept apart from pmsonline, which sync-app-tables.ps1 drops and replaces table by table; nothing here is ever synced.
#
# Runs automatically on first start with an empty data volume (when APP_DB_PASSWORD is set in deployment/infra/.env).
# On an existing volume, run it once by hand:
#   docker exec -e APP_DB_PASSWORD=... postgres sh /docker-entrypoint-initdb.d/002_app_db.sh
# Safe to re-run: it creates what is missing and resets the role's password.
set -eu

if [ -z "${APP_DB_PASSWORD:-}" ]; then
  echo "002_app_db: APP_DB_PASSWORD not set, skipping the pms_app database"
  exit 0
fi

PSQL="psql -v ON_ERROR_STOP=1 --username ${POSTGRES_USER:-postgres} --dbname postgres -At"

$PSQL -v pw="$APP_DB_PASSWORD" <<'SQL'
SELECT format('CREATE ROLE pms_app LOGIN PASSWORD %L', :'pw') WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pms_app')
\gexec
SELECT format('ALTER ROLE pms_app LOGIN PASSWORD %L', :'pw')
\gexec
SELECT 'CREATE DATABASE pms_app OWNER pms_app' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'pms_app')
\gexec
REVOKE CONNECT, TEMPORARY ON DATABASE pms_app FROM PUBLIC;
SQL

# The backend creates its tables in schema public on start; the owner role needs it.
psql -v ON_ERROR_STOP=1 --username "${POSTGRES_USER:-postgres}" --dbname pms_app -c "ALTER SCHEMA public OWNER TO pms_app"
echo "002_app_db: pms_app ready"
