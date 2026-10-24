#!/bin/sh
# One-shot job before the MLflow server (design 6.2, 6.4 least privilege): the login role mlflow
# owns the database mlflow (created by the PostgreSQL init script) and nothing else. Idempotent: a
# rerun keeps the role and applies a changed MLFLOW_DB_PASSWORD. The password goes to psql as a
# variable and is never printed.
set -eu
: "${MLFLOW_DB_PASSWORD:?set MLFLOW_DB_PASSWORD in .env}"
psql -v ON_ERROR_STOP=1 -q -d postgres -v pw="$MLFLOW_DB_PASSWORD" <<'SQL'
SELECT 'CREATE ROLE mlflow LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'mlflow')\gexec
SELECT 'CREATE DATABASE mlflow' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'mlflow')\gexec
ALTER ROLE mlflow WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD :'pw';
ALTER DATABASE mlflow OWNER TO mlflow;
SQL
echo "role mlflow owns database mlflow"
