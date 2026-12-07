# Synthetic jobs runtime helpers

`seed` is an explicit NEW own jobs-DB tool. It uses existing migrations, cohort capture, descriptor types and canonicalization; all SQL values are parameters and only internally selected table/schema names enter SQL. It requires the dedicated `jobs@postgres/jobs` connection and a fresh run namespace, never the portal database. Accounts are finite synthetic sessions with private token output; product passwords/sessions are not copied.

`guard` is a Linux-arm64 executable built from this checkout for the distroless backend image. It refuses expired startup, forwards SIGTERM/SIGINT and stops its child at the original run deadline. It does not renew any deadline. PostgreSQL/Rabbit remain durable infrastructure until explicit own-run down.

`ml-pin.py` runs only in the selected current ML image. It imports the trusted local `stage1_binary_v1` bundle into a NEW per-run registry and calls the existing `describe_execution_pin`; no predictor, decision or SHAP is replaced.

The collection HTTP fixture and policy generator are compiled/imported unchanged from `test/runtime/collection`. That fixture produces explicitly synthetic source bytes and counts forbidden ML RPC. It does not serve model predictions. Q1/C1 use the real current ML service and actual execution pin; unsupported input/model outcomes remain actual failures.

`smoke.py`, invoked by `jobs.sh smoke RUN_DIR`, uses the existing HTTP submit/status interfaces, checks atomic job/outbox and replay, waits for the actual worker terminal, restarts the worker, republishes the same persisted opaque wake through the accepted Rabbit publisher, and checks queue drain/quarantine and whole durable result/checkpoint/capture hashes. It preserves a private receipt. A successful delivery path with a failed model terminal is reported as such, never as a successful prediction.

Prerequisites: Docker Compose v2, Go1.25+, local current candidate images, exact local contracts source and trusted model/schema. `jobs.sh` accepts `GO_BIN`; for this Mac it also finds the already-installed1.25.12 toolchain when Go is absent from PATH. Builds use their own per-run GOWORK and offline module cache. No task-folder dependency, pull, package install, global cleanup or production guard change.
