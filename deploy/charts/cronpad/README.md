# cronpad Helm Chart

Deploys cronpad on Kubernetes as a single-replica `Recreate` Deployment with a
`ReadWriteOnce` PersistentVolumeClaim for SQLite (`cronpad.db`, `history.db`, and
the rebuildable `cronpad-queue.db`).

## Install

Create a Secret with your encryption key and authentication configuration:

```sh
kubectl create secret generic cronpad-env \
  --from-literal=CRONPAD_SECRETS__ENCRYPTION_KEY="$(openssl rand -base64 32)" \
  --from-literal=CRONPAD_AUTH__GITHUB__CLIENT_ID="<client-id>" \
  --from-literal=CRONPAD_AUTH__GITHUB__CLIENT_SECRET="<client-secret>"
```

Install the chart from this repository:

```sh
helm upgrade --install cronpad ./deploy/charts/cronpad \
  --set config.publicUrl=https://cron.example.com \
  --set secrets.existingSecret=cronpad-env \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=cron.example.com \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix
```

## Storage and backups

- Always back `persistence.storageClass` with local or block storage (EBS, GCE PD,
  Longhorn, OpenEBS). Never mount SQLite over NFS, SMB, or EFS.
- To turn on continuous Litestream replication to S3-compatible storage, add
  `LITESTREAM_REPLICA_URL` (and credentials, or IRSA/Workload Identity annotations
  on `serviceAccount.annotations`) to your `secrets.existingSecret`.

## Metrics

Enable Prometheus scraping (and an optional Prometheus Operator `ServiceMonitor`):

```sh
helm upgrade --install cronpad ./deploy/charts/cronpad \
  --set secrets.existingSecret=cronpad-env \
  --set metrics.enabled=true \
  --set metrics.serviceMonitor.enabled=true
```
