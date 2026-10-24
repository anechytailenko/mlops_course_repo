# Airflow for the lakehouse DAGs (design 6.2): the official image plus the two libraries it lacks.
# psycopg 3, pyarrow and boto3 are already in the image; the package news is mounted from src/.
FROM apache/airflow:3.3.1-python3.13
RUN pip install --no-cache-dir deltalake==1.6.6 duckdb==2.0.1
