#!/usr/bin/env bash
set -euo pipefail

: "${AWS_ACCESS_KEY_ID:=test}"
: "${AWS_SECRET_ACCESS_KEY:=test}"
: "${AWS_DEFAULT_REGION:=${AWS_REGION:-us-east-1}}"
: "${LAMBDA_ENDPOINT:=http://127.0.0.1:3002}"
: "${SQS_ENDPOINT:=http://127.0.0.1:9324}"

export AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_DEFAULT_REGION

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

queue_name="cli-smoke-$$"
payload_file="$tmpdir/payload.json"
out_file="$tmpdir/out.json"

printf '{"hello":"cli"}\n' >"$payload_file"

queue_url="$(
  aws --endpoint-url "$SQS_ENDPOINT" sqs create-queue \
    --queue-name "$queue_name" \
    --attributes VisibilityTimeout=5 \
    --query QueueUrl \
    --output text
)"

queue_arn="$(
  aws --endpoint-url "$SQS_ENDPOINT" sqs get-queue-attributes \
    --queue-url "$queue_url" \
    --attribute-names QueueArn \
    --query 'Attributes.QueueArn' \
    --output text
)"

aws --endpoint-url "$LAMBDA_ENDPOINT" lambda list-functions >/dev/null
aws --endpoint-url "$LAMBDA_ENDPOINT" lambda get-function-configuration --function-name demo >/dev/null
aws --endpoint-url "$LAMBDA_ENDPOINT" lambda invoke --function-name demo --payload "file://$payload_file" "$out_file" >/dev/null

uuid="$(
  aws --endpoint-url "$LAMBDA_ENDPOINT" lambda create-event-source-mapping \
    --function-name demo \
    --event-source-arn "$queue_arn" \
    --batch-size 2 \
    --function-response-types ReportBatchItemFailures \
    --query UUID \
    --output text
)"

aws --endpoint-url "$LAMBDA_ENDPOINT" lambda list-event-source-mappings --function-name demo >/dev/null
aws --endpoint-url "$LAMBDA_ENDPOINT" lambda get-event-source-mapping --uuid "$uuid" >/dev/null
aws --endpoint-url "$LAMBDA_ENDPOINT" lambda delete-event-source-mapping --uuid "$uuid" >/dev/null

echo "AWS CLI smoke workflow completed"
