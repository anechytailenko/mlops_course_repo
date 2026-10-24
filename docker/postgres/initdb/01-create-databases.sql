-- Runs once, on the first start of an empty volume (design 6.2: one database per owner).
-- newsroom: article-service (OLTP, current state only); inference: classifier-service;
-- airflow and mlflow: metadata of those tools. Tables are created by Alembic, not here.
CREATE DATABASE newsroom;
CREATE DATABASE inference;
CREATE DATABASE airflow;
CREATE DATABASE mlflow;
