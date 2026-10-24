#!/bin/sh
# Creates the buckets of design 6.2 on MinIO once; a bucket that exists is left as it is.
# Runs in the one-shot compose service minio-buckets (amazon/aws-cli) after minio is healthy.
set -eu
for bucket in lake dvc mlflow media; do
  if aws --endpoint-url "$S3_ENDPOINT" s3api head-bucket --bucket "$bucket" 2>/dev/null; then
    echo "exists  $bucket"
  else
    aws --endpoint-url "$S3_ENDPOINT" s3api create-bucket --bucket "$bucket" >/dev/null
    echo "created $bucket"
  fi
done
