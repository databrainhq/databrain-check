# databrain-check

One read-only command that answers three questions about running [Databrain](https://usedatabrain.com):

| Mode | The question | Who runs it |
|---|---|---|
| `install` | Can this machine (and this database) run Databrain self-hosted? | A team about to install Databrain, on any cloud or on-prem |
| `upgrade` | Is this 1.2.x install ready for Databrain 2.0? | A self-hosted customer before the upgrade window |
| `prospect` | What does this data warehouse look like to Databrain? | A team trying Databrain, on a call with us |

It writes two files: `report.html` (open it in a browser) and `report.json` (send it to us if you want to).
`upgrade` also writes `runbook.md`: the 2.0 upgrade steps for your install only. Nothing leaves your machine
unless you send it.

## What it never does

- It never writes to a database. Database checks run in a read-only transaction where the engine supports one.
- It never sends anything over the network, except the reachability checks it lists in the report
  (for example "can this server reach public.ecr.aws").
- On your warehouse (`prospect`) it never reads table rows. It reads catalog data only: versions, schema,
  table and column names, and the row estimates the database already keeps. It never runs `count(*)`.
  On Databrain's own database (`install`, `upgrade`) it runs the read-only checks from the upgrade guide.
- It never prints passwords. Database URLs are shown without the user and password. Environment variables
  are shown by name only, except an allowlist of plain settings such as `HOSTED_APP_URL`.

Run `databrain-check <mode> --show-queries` to print every query a mode can run, before you run it.

## Install

With Node.js 18 or newer (no install step, nothing runs at install time):

```sh
npx @databrainhq/check upgrade
```

`@databrainhq/check` is one small package (about 9 KB) with no dependencies and no install script. On first
run it downloads only the binary for your OS and CPU from this version's
[GitHub release](https://github.com/databrainhq/databrain-check/releases), checks its SHA-256 against the hash
inside the npm package, and keeps it in `~/.cache/databrain-check`. If the hash does not match, nothing runs.
Each version is published by this repo's GitHub Actions with
[npm provenance](https://docs.npmjs.com/generating-provenance-statements), so the npm page links the package,
and the hashes in it, to the exact commit and build.

Offline, or a server that cannot reach github.com: download the binary yourself and run
`DATABRAIN_CHECK_BINARY=/path/to/databrain-check npx @databrainhq/check upgrade`. It is checked against the same hash.

Without Node.js, download the archive for your platform from
[Releases](https://github.com/databrainhq/databrain-check/releases), check it, and unpack it. It is one
file with no dependencies.

```sh
# check the download against the published checksums
sha256sum -c checksums.txt --ignore-missing
# or check that GitHub Actions built it from this repo
gh attestation verify databrain-check_*_linux_amd64.tar.gz --repo databrainhq/databrain-check
```

[`install.sh`](install.sh) does the same download and checksum check for Linux and macOS. Read it before you run it.

## Use

Give the database URL in a variable, not on the command line (flags show in the process list).
In `prospect` mode, if you set nothing, the tool asks for it and hides what you type (`--ask-db` does
the same in the other modes). Without a database, `install` and `upgrade` check only the machine and
the services.

```sh
export DATABRAIN_CHECK_DB_URL='postgres://user:pass@db.internal:5432/databrain'

npx @databrainhq/check install    # or: databrain-check install
databrain-check upgrade            # before the 2.0 upgrade
databrain-check prospect           # on a warehouse, with a read-only login
databrain-check prospect --hide-names   # same, with schema and table names hashed
```

Exit code: `0` all passed, `1` warnings, `2` at least one blocker.

### `install`

- Machine: CPU architecture, cores, memory (and the container limit), free disk.
- Where it runs: AWS, Google Cloud or Azure (instance type and region only, from the cloud's metadata
  service; `--no-cloud-metadata` turns this off), Kubernetes, Amazon ECS.
- Tools: Docker Compose v2, or `kubectl` and `helm`.
- The database for Databrain's own data: Postgres 14 or newer, or CockroachDB v25.2, v25.4, v26.2 or v26.4;
  the `vector` extension; the right to create tables; whether a connection pooler sits in front.
- Network: whether the server can reach the Databrain image registry and update hosts.
  `--no-network` makes no call to the internet: it skips these hosts and the cloud metadata service. The tool
  then connects only to your database and to your own app address (`--app-url` or `HOSTED_APP_URL`).

### `upgrade`

Everything in `install`, plus:

- The Databrain services it finds through Docker, Kubernetes (`kubectl`) or Amazon ECS (`--ecs`, through the
  `aws` CLI), their image tags, and the settings 2.0 needs (`HOSTED_APP_URL`).
- The pre-checks from the 2.0 upgrade guide, section "Before the window": duplicate API token names,
  column order on CockroachDB, the CockroachDB `read_committed` setting, copied client dashboards.
- Empty values and missing defaults in the 23 columns the upgrade makes NOT NULL (for example
  `datamartTables.isHide` or `externalDashboards.metadata`). The upgrade sets each empty value to the default;
  the report shows how many rows it changes (`conversationMemory.isActive` becomes `false`). It warns when an empty
  client column type reads `NUMBER` today through another row, because it reads `STRING` after the upgrade.
- The migration version, object counts and database size, so we can plan the window with you.

It then writes `runbook.md`: the 2.0 upgrade steps for the platform it found (Docker Compose, Kubernetes with
or without Helm, Amazon ECS), filled in with your names. Your namespace, release, workloads and replica counts,
your ECS services and task definitions, your Compose folder and files, and the 2.0 image for each service in
your own registry. It starts with what to fix before the window, from the checks above. The upgrade guide is
still the reference: where the two differ, follow the guide and tell us.

To make the runbook again from a saved report, for example one a customer sent you:

```sh
databrain-check runbook report.json    # writes runbook.md next to report.json
```

### `prospect`

Connect with a read-only login. It reads:

- Engine, version and round-trip time.
- Whether the login can write (we recommend it cannot).
- Size: schemas, tables, columns, the 10 largest tables by the database's own estimate.
- Shape: how your data separates customers (a shared tenant column, or one schema per customer),
  time columns, JSON columns.

Supported warehouses: PostgreSQL, CockroachDB, Amazon Redshift, MySQL and MariaDB, SQL Server, ClickHouse,
Snowflake, Databricks and BigQuery.

```
postgres://user:pass@host:5432/db          (also cockroachdb, redshift)
mysql://user:pass@host:3306/db
sqlserver://user:pass@host:1433?database=db
clickhouse://user:pass@host:9000/db
snowflake://user:pass@account/db/schema?warehouse=wh
databricks://token:dapi...@host:443/sql/1.0/warehouses/id
bigquery://project?credentials=/path/to/key.json
```

## Share the report

Open `report.html` and read it. If you are happy to share it, send `report.json` to your Databrain contact.
The files are created readable by you only.

## Build from source

```sh
go build -trimpath -o databrain-check .
```

## License

Apache-2.0
