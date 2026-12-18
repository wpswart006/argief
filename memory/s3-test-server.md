---
name: s3-test-server
description: How to run a throwaway S3 server in Docker for argief's S3 tests; MinIO images can't be pulled
metadata:
  type: reference
---

MinIO no longer publishes pullable images (`minio/minio` on Docker Hub and `quay.io/minio/minio`
both refused pulls on 2026-12-17). Use Garage `dxflrs/garage:v1.1.0`, which pulls fine and
enforces S3 signatures.

The Docker daemon may not share this shell's filesystem, so copy the config in with
`docker cp` instead of a bind mount. Port 3900 published on 127.0.0.1 is reachable from the shell.

```
cat > garage.toml <<EOF
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
[s3_api]
s3_region = "garage"
api_bind_addr = "[::]:3900"
root_domain = ".s3.garage.localhost"
EOF
docker create --name argief-garage -p 3900:3900 dxflrs/garage:v1.1.0
docker cp garage.toml argief-garage:/etc/garage.toml && docker start argief-garage
G="docker exec argief-garage /garage"
$G layout assign -z dc1 -c 1G $($G status | awk '/NO ROLE ASSIGNED/{print $1}')
$G layout apply --version 1
$G bucket create test
$G key create argief-key            # prints Key ID and Secret key
$G bucket allow --read --write --owner test --key argief-key
ARGIEF_S3_TEST_URL=s3+http://127.0.0.1:3900/test AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... go test ./store
docker rm -f argief-garage
```

To list the bucket directly: `curl --aws-sigv4 "aws:amz:garage:s3" --user "$ID:$SECRET" "http://127.0.0.1:3900/test?list-type=2"`.
