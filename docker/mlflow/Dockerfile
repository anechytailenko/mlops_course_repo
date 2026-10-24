# MLflow tracking server and registry (design 6.2): the official image plus what it lacks for a
# PostgreSQL backend store (psycopg2) and an S3 artifact store on MinIO (boto3, as pinned in uv.lock).
FROM ghcr.io/mlflow/mlflow:v3.16.1
RUN pip install --no-cache-dir psycopg2-binary==2.9.10 boto3==1.43.117
