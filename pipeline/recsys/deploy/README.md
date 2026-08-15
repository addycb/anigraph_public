# XSimGCL DigitalOcean Runs

Additive remote-run helpers for XSimGCL trials on a GPU droplet.

Principles:

- no writes to production DB
- no reuse of the default `pipeline/recsys/output/`
- one isolated output dir per trial
- training happens on the droplet
- export/clustering/import stay local unless explicitly invoked

## Trial dirs

- `--dim 128` → `pipeline/recsys/output_do_xsimgcl_d128`
- `--dim 256` → `pipeline/recsys/output_do_xsimgcl_d256`

These dirs contain:

- local export data (`interactions.npz`, indices, popularity)
- remote-synced checkpoints/logs (`best_model.pt`, `best_embeddings.pt`, `checkpoint.pt`, `remote.out`, `remote.status`)
- local post-process outputs after `postprocess_local.sh`

## Typical flow

Create droplet:

```bash
source ~/.config/do/anigraph.env
DO_SSH_KEY_ID=55777025 bash pipeline/recsys/deploy/create_droplet.sh
```

Wait until ready:

```bash
bash pipeline/recsys/deploy/wait_ready.sh root@$IP
```

Run a trial:

```bash
REMOTE=root@$IP bash pipeline/recsys/deploy/run_all.sh --dim 128
REMOTE=root@$IP bash pipeline/recsys/deploy/run_all.sh --dim 256
```

Post-process locally after sync-back:

```bash
bash pipeline/recsys/deploy/postprocess_local.sh --dim 128
bash pipeline/recsys/deploy/postprocess_local.sh --dim 256
```

Delete droplet:

```bash
source ~/.config/do/anigraph.env
doctl compute droplet delete xsimgcl-mi300x -f
```
