#!/usr/bin/env bash
# One-shot job airflow-init (design 6.2, 6.4): migrates the metadata database `airflow`, then makes
# sure the UI user exists with the password AIRFLOW_ADMIN_PASSWORD from .env. FAB keeps only a hash
# of it in the database; a changed password in .env is applied on the next make up.
set -euo pipefail
airflow db migrate
user="${AIRFLOW_ADMIN_USER:-admin}"
if airflow users list --output plain 2>/dev/null | awk '{print $2}' | grep -qx "$user"; then
  airflow users reset-password --username "$user" --password "$AIRFLOW_ADMIN_PASSWORD" >/dev/null
  echo "airflow user $user exists: password set from AIRFLOW_ADMIN_PASSWORD"
else
  airflow users create --username "$user" --password "$AIRFLOW_ADMIN_PASSWORD" \
    --firstname Newsroom --lastname Admin --role Admin --email admin@newsroom.local >/dev/null
  echo "airflow user $user created"
fi
