# Changelog

All notable changes to ARTEX are documented in this file.
Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added
- `ARTEX_NOISE_PROFILE` paces traffic to targets per host: `quiet` (2 requests/s, burst 4), `balanced` (5/s, burst 10) or `aggressive` (20/s, burst 40), with jitter; `off`, the default, changes nothing. It applies to every request through the recording proxy, so chat agents' shell commands and `traffic_replay` are covered: per request inside an intercepted tunnel and for plain HTTP, once per connection for a passthrough tunnel. The proxy applies rate and jitter only, with no in-flight limit. A request waits at most 30 seconds; one that would wait longer is held for the full 30 seconds and then goes out unpaced, without using the host's budget. The `enrich_*` HTTP probe is paced too, with a per-host in-flight limit, and retries `429`/`503` with backoff. `serve` reports the active profile, or an unknown name, at startup, and logs the paced requests per host each minute. Spellings of one host share its budget (case, a trailing dot, IDNA, an IPv4-mapped IPv6 address, a port with leading zeros, the default port), so `Example.com.` or `example.com:0443` gets no fresh budget. `docker-compose.yml` passes the variable through. See [Pacing](https://artex-cc.com/docs/configuration/#pacing).
- `serve` writes an audit log: append-only JSON lines in `<data>/audit/` (`--audit-dir` or `ARTEX_AUDIT_DIR`), one file per stream (`target.jsonl`, `agent.jsonl`, `anthropic.jsonl`), all created at startup so a log shipper can attach before the first event (#357). Each line is one JSON object written in a single `write`, starting with an RFC 3339 nanosecond `time`, with OpenTelemetry field names, a ULID `log.record.uid`, a per-stream `artex.seq`, and `artex.truncated` when an event over 16 KiB was cut. Files rotate by rename at 100 MiB or a new UTC day to names outside `*.jsonl`, and generations before the latest rotated one are gzipped. Each stream gets an `artex.heartbeat` record with counters every 60 seconds (`ARTEX_AUDIT_HEARTBEAT`). Files are `0640` in a `0750` directory. This adds the writer and file contract only; nothing emits tool call or traffic events yet. See [Audit log](https://artex-cc.com/docs/configuration/#audit-log).

### Changed
- The recording proxy no longer holds a response while it writes the full-text index. Recording put the trigram index of each body (up to 4 MiB) in the same transaction as the exchange, under the recorder's write lock and before the client got its response, so a 1 MiB script added about 60 ms to its own response, and every response recorded behind it waited too. The index text now goes into `ex_fts_pending` with the exchange and a background worker indexes it; with the worker idle, recording a 1 MiB script takes about 7 ms. Body searches (`traffic_search` `body_contains`, the Traffic page's body filter) wait up to 30 seconds for entries recorded before them, so they still find everything recorded before the search; the broad search box and HAR export don't wait. Deleting traffic also removes its pending index text. Entries left by a crash or a stop are indexed on the next start. Under a burst of large bodies a recording can still wait behind the entry being indexed, since both need the write lock.

### Fixed
- `serve --proxy host:0` no longer has a window where another process can take the proxy port. The port was resolved by binding a throwaway listener and closing it before go-mitmproxy bound the same port again; the proxy now serves on the listener `serve` binds at startup. This bumps `github.com/lqqyt2423/go-mitmproxy` to v1.9.6-0.20261129040222-c58f1cc93aea for `Proxy.Serve`, an untagged commit on its main branch, until a release includes it. The same bump brings its fix for a data race that could close an intercepted connection before a `Connection: close` response reached the client.
- `traffic_clear` no longer deletes traffic that a finding cites as evidence, and every call is now recorded (#369). It deleted every exchange whose host matched the substring, including the ones `bind_finding_traffic` had bound to findings, so a finding could lose its proof without a trace. Exchanges bound to any finding are now kept, and the result reports `kept_as_evidence` next to `deleted`. Each call, including one that fails, writes a `traffic_clear` entry to the activity log with the host pattern and the counts, which `list_activity` and the web UI's Activity page show. If the bindings cannot be read, nothing is deleted.
- Scope no longer accepts a rule that covers a whole public suffix or most of the internet. `com`, `co.uk`, `*.com` and `*.github.io` matched every host under them, so one mistyped line, or an agent's `add_company_scope` that an operator approved in passing, put every `.com` site in scope for the Bash scope hook and every scope-checked tool. Company scope, `add_task_scope` (`root_domain`, `subdomain`, `cidr`) and the web UI now refuse public suffixes (including wildcard-only ccTLDs such as `np` and IDN forms), IPv4 ranges wider than `/16` outside private, CGNAT and loopback space, IPv4 ranges wider than `/8` anywhere, IPv6 ranges wider than `/32`, and IPv4-mapped prefixes that would cover the same IPv4 space, with an error that says why. Single-label lab names such as `juiceshop` still work. Rules already stored, or brought in by an engagement import, stay in the database but are skipped by scope checks and the untested-asset listing, with a warning in the log and the skipped rules named in the scope-check reason. Plugins get them in `config.in_scope` with kind `refused`, which matches nothing. A domain entry given as an IP is refused with a pointer to `ip` or `cidr`; `home.arpa` names are accepted.

## [0.9.0] - 2026-11-29

### Upgrade notes
This release gives web UI chat agents a shell and enforces the Intercept rules on their tool calls. Docker users get both on the first start, so read these before upgrading a stack that runs unattended.

- **Chat agents can run shell commands.** In the Docker image (any `serve` running as root on Linux), each chat conversation gets the `Bash` tool. Commands run as an unprivileged user (uid and gid `10001`) with an allowlisted environment, cannot read the data directory or the `claude` login, and are refused when they name a target outside the approved scope. With `--proxy`, their HTTP and HTTPS traffic is recorded. To keep v0.8's ARTEX-tools-only chat, start with `ARTEX_CHAT_SHELL=off`. Outside Docker, `serve` run as your own user keeps the shell off unless you set `ARTEX_CHAT_SHELL=on`, which runs commands as you. See [Chat shell](https://artex-cc.com/docs/web-ui/#chat-shell).
- **Intercept rules are enforced.** Every chat tool call is checked against the rules on the **Intercept** page; `ask` calls wait for **Approve** or **Deny** in the conversation for up to `ARTEX_APPROVAL_TIMEOUT` (default `5m`) and are then denied. The seeded "ask for every `Bash` call" rule becomes "ask for high-risk shell commands" where you left it unchanged, so an unattended run only stops on destructive, privilege, secret-reading, exfiltration or exploitation commands. Review your own rules before upgrading: an `ask` rule you added now blocks until someone answers. See [Intercept rules](https://artex-cc.com/docs/web-ui/#intercept-rules).
- **Chat no longer loads your own Claude Code config.** Conversations load only the runner's settings: not your `~/.claude` settings, plugins, skills or `CLAUDE.md`, which the Docker mount used to bring in, and never settings from the workspace. Set `ARTEX_CHAT_USER_CONFIG=1` if your login needs your user settings, such as an `apiKeyHelper`.
- **Usage limits pause chat instead of wrapping it up.** A conversation that starts with a usage window already over a wrap-up threshold is paused as `held` with **Proceed anyway** and **Wrap up**, instead of being told to stop. See [Web UI runner](https://artex-cc.com/docs/hands-free/#web-ui-runner).
- `docker-compose.yml` now sets its project name to `artex-cc` and tags the image `artex-cc:local`, so the image, containers (`artex-cc-artex-1`, `artex-cc-postgres-1`) and volumes no longer depend on the checkout folder's name. An existing Docker stack starts with empty `artex-cc_pgdata` and `artex-cc_data` volumes: start it with `COMPOSE_PROJECT_NAME=<old-folder>` to keep the old volumes, or copy them across once. See [Docker starts with an empty engagement after upgrading](https://artex-cc.com/docs/troubleshooting/#docker-starts-with-an-empty-engagement-after-upgrading).

### Added
- The web UI runner sets wrap-up from each conversation's `rate_limit_event`s, one signal per window with source `web runner`: `five_hour` `soft` at 0.85 and `hard` at 0.95, `seven_day` `soft` at 0.95, `hard` at 0.95 or `status: rejected`, and a clear below soft (`ARTEX_WRAPUP_SOFT`, `ARTEX_WRAPUP_HARD`, `ARTEX_WRAPUP_WEEKLY_SOFT`). A window that resets in under ten minutes only pauses new claims at `hard`. Once per episode, each conversation in a turn gets a queued message with the checklist; at `hard`, one in a turn with no output or ARTEX tool call for `ARTEX_WRAPUP_GRACE` (default `3m`) is stopped and marked `limited`; idle conversations are left alone. With `ARTEX_WRAPUP_RESUME=1`, `limited` conversations resume shortly after their window resets. See [Web UI runner](https://artex-cc.com/docs/hands-free/#web-ui-runner).
- `ARTEX_WRAPUP_BUDGET_USD` sets a spend budget for sessions without usage-limit readings (API key, Bedrock, Vertex, Foundry): the runner's spend over every web UI conversation in the data directory drives window `budget`, `soft` at the soft share and `hard` at 100%, re-signaled every five minutes while over it. CLI sessions can feed their own spend with `artex-cc wrapup signal`.
- The web UI's **Settings > LLM** page has a **Wrap-up** card with these knobs, also in `GET` and `PUT /api/llm/settings` as `wrapup_soft`, `wrapup_hard`, `wrapup_weekly_soft`, `wrapup_grace_seconds`, `wrapup_resume` and `wrapup_budget_usd`. The environment variables set their defaults. Only fields the operator changes are saved, and they take precedence and apply at once; an empty field, or **Reset to environment defaults**, unsets them. `GET` also returns `wrapup_saved`, and a `llm.json` that does not validate is ignored with a warning.
- A web UI conversation whose session starts already over a wrap-up threshold, such as weekly usage at 95%, is now paused as `held` before the agent acts, instead of being told to wrap up and refusing work. Its transcript shows the usage with **Proceed anyway**, which clears wrap-up until the window resets and resumes it, and **Wrap up**, which sends the checklist, plus how to raise the thresholds or turn automatic wrap-up off. Sending a message while such a wrap-up is in force asks first. The choice is also `POST /api/wrapup/decision`, and `GET /api/wrapup` reports `decided`. See [Web UI runner](https://artex-cc.com/docs/hands-free/#web-ui-runner).
- Web UI chat agents can run shell commands. Where `serve` runs as root on Linux, as in the Docker image, each conversation's `claude` gets the `Bash` tool, and every command runs as an unprivileged executor user (`ARTEX_EXEC_UID`/`ARTEX_EXEC_GID`, default `10001`) without the server's secrets in its environment, so it cannot read the data directory, the identity key or the `claude` login. A `PreToolUse` hook blocks any command that names an IP, CIDR, IP range, URL or `host:port` outside the approved engagement scope. `ARTEX_CHAT_SHELL` (`auto`, `on`, `off`) controls it. The image now ships `bash` and `iproute2`, and `nmap` with the raw-socket capability so ping sweeps work unprivileged. See [Chat shell](https://artex-cc.com/docs/web-ui/#chat-shell).
- The web UI's **Intercept** rules now apply to chat agents. Every tool call, ARTEX tools included, goes through a `PreToolUse` hook; of the enabled rules that match, `deny` beats `ask` beats `allow`, and an unmatched call is allowed. A new `risk` scope matches shell commands by a fixed risk score (destructive commands and reverse shells are `high`). A call an `ask` rule matches waits for **Approve** or **Deny**, shown in the conversation and on the Approvals tab, and is denied after `ARTEX_APPROVAL_TIMEOUT` (default `5m`). See [Intercept rules](https://artex-cc.com/docs/web-ui/#intercept-rules).
- With `serve --proxy`, chat agents' shell commands go through the recording proxy: they get `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY`, and `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `GIT_SSL_CAINFO` and `NODE_EXTRA_CA_CERTS` trust the proxy's CA alongside the system's, so their HTTP and HTTPS traffic is recorded and can be bound to findings. `claude` itself stays off the proxy.

### Changed
- `docker-compose.yml` also passes `ARTEX_CHAT_SHELL`, `ARTEX_APPROVAL_TIMEOUT` and `ARTEX_CHAT_USER_CONFIG` into the container, so `ARTEX_CHAT_SHELL=off docker compose up -d` works without an override file.
- The chat shell's commands now run through `artex-cc exec-shell` (was `exec-drop`), with or without the privilege drop, and their environment is rebuilt from an allowlist instead of the server's environment less known secret names, so a credential under an unexpected name no longer reaches them.
- The seeded Intercept rule "ask for every `Bash` call", never enforced until now, becomes "ask for high-risk shell commands" wherever it is unchanged, so enforcing rules does not make every command wait. The chat shell's scope hook is now `artex-cc hook pre-tool-use` on `/runner/pretooluse`, covering every tool.
- A message sent while an undecided wrap-up from the usage windows is already in force is held before it reaches `claude` and sent as is when the operator proceeds, instead of starting a turn the runner then interrupts. With the chat shell on, a `Bash` command before the session's first tool result, when `claude` has not yet reported usage, or while a hold is under way, is refused with a note to run it again.
- When `serve --web` shuts down, it refuses new conversations, conversations in a turn get the wrap-up message, and a `hard` manual wrap-up stops new claims engagement-wide, CLI sessions included, while the runner waits for each conversation in a turn to go quiet for the grace period or end its turn. The wait is shared and bounded by `--timeout` less 13 seconds. The runner then interrupts every conversation and ends the wrap-up it set. The HTTP server now stops after the conversations, so they can reach `/mcp` while wrapping up.
- Stopping a web UI conversation now leaves it idle even if it was `limited`.
- A manual wrap-up signal with `resets_at` from an operator source now expires then, instead of lasting until cleared.

### Fixed
- Web UI chat conversations loaded project and local Claude Code settings from their workspace, which the chat shell can write, so an agent could plant a `.claude/settings.json` whose hooks or `env` undo the shell's privilege drop. Each conversation's `claude` now runs with `--setting-sources ""` and loads only the runner's own settings. By default it also leaves out the server user's settings, plugins, skills and `CLAUDE.md`, which the Docker image's `~/.claude` mount brought into every conversation; `ARTEX_CHAT_USER_CONFIG=1` loads them again. See [Chat isolation](https://artex-cc.com/docs/web-ui/#chat-isolation).
- Web UI usage totals summed each result's `total_cost_usd`, which is the `claude` process's running total, so a conversation's cost was counted once per turn. The runner now records each turn's cost on its result event (`turn_cost_usd`), counted from zero for each `claude` process, and totals sum those. Events from before the upgrade are counted by the rise between results instead, so displayed totals for existing conversations drop, often several-fold.

## [0.8.1] - 2026-11-29

### Fixed
- Web UI chat text no longer runs off the side of the transcript: a long unbroken token, code line or table cell widened the whole transcript past the pane, because the scroll area laid its content out as a table. Text now wraps, and code blocks and tables scroll sideways in their own box. The same applies to the conversation list, Findings and Traffic.

## [0.8.0] - 2026-11-29

### Upgrade notes
This release changes how a `serve --web` server, and so the Docker image, starts, and which of its secrets survive a restart. Each note says what changed and how to get the v0.7.x behavior back where there is a way. Rebuild the image (`docker compose up --build`) to pick these up.

- **Startup banner.** Every `serve --web` start, native or Docker, prints a banner on stderr with the URL, the setup token and a `/setup#token=...` link while no password is set (a log-in line after), the `/mcp` endpoint and where its bearer is, the proxy and where its credentials are, and how to show it again. It replaces v0.7.x's "No web UI password is set" line and, like it, stays out of the web UI's Logs page. There is no switch to turn it off. On a stack that is already running, `docker compose up` only attaches, so print the banner with `docker compose exec artex artex-cc web-info --data /app/data` (native: `artex-cc web-info --data DIR`).
- **Docker first-run output.** The first Docker start no longer prints `artex-cc init`'s output, which described a host stdio setup with container paths. It cannot be brought back. Its two useful parts are in the docs: the Docker stdio MCP config in [Getting started](https://artex-cc.com/docs/getting-started/#docker), and the proxy CA, which you copy out with `docker compose cp artex:/app/data/traffic/_ca/mitmproxy-ca-cert.pem ./artex-ca.pem` and trust as in [Proxy CA trust](https://artex-cc.com/docs/configuration/#proxy-ca-trust).
- **The setup token persists.** It is kept owner-only in `setup-token.json` in the data directory until a password is set, so a restart prints the same token, and a token from an earlier start keeps working. The file is deleted once the password is set. To get a new token per start as in v0.7.x, delete the file before starting: `docker compose exec artex rm /app/data/setup-token.json && docker compose restart artex`. Because the token now stays valid until used, set the password soon after the first start, and treat old container logs as holding a live token until then.
- **The MCP bearer persists.** `serve --web` generates the `/mcp` bearer once, keeps it owner-only in `mcp-token` in the data directory and reuses it, so MCP client configs keep working across restarts. The first start after upgrading has no `mcp-token` yet and generates a new token, so update client configs once from `mcp-config.json`.
  - To rotate it: `docker compose exec artex rm /app/data/mcp-token && docker compose restart artex` (native: delete `mcp-token` and restart), then update client configs.
  - To get a new token on every start, as in v0.7.x: pass a fresh `ARTEX_MCP_TOKEN` at each start, for example `ARTEX_MCP_TOKEN=$(openssl rand -hex 32) artex-cc serve --web ...`, or `ARTEX_MCP_TOKEN=$(openssl rand -hex 32) docker compose up -d`, which recreates the container when the value changes (`docker compose restart` keeps the value the container was created with). Deleting `mcp-token` before each start also works.
- **`ARTEX_MCP_TOKEN` now applies under `--web`**, which ignored it in v0.7.x, and the compose file passes it from your shell into the container. If your shell exports `ARTEX_MCP_TOKEN` for another server, a `--web` server started from that shell, Docker included, now uses that value instead of `mcp-token`. To keep using `mcp-token`, start it without the variable, for example `env -u ARTEX_MCP_TOKEN docker compose up -d`. The variable takes precedence over `mcp-token` but does not overwrite it.
- **Host ports.** `docker-compose.yml` publishes `127.0.0.1:${ARTEX_WEB_PORT:-9400}` and `127.0.0.1:${ARTEX_PROXY_PORT:-8788}`. The defaults are the v0.7.x ports, so nothing changes unless you set them. If you edited the `ports:` lines of the compose file, set these variables instead. The ports inside the container stay 9400 and 8788, so `mcp-config.json` still names `http://127.0.0.1:9400/mcp`; on the host, use the port you published.
- **`ARTEX_PUBLIC_URL` and `ARTEX_PUBLIC_PROXY`** only change the addresses the banner and `web-info` print. The image sets them to `http://localhost:9400` and `localhost:8788`, and compose sets them from the two port variables. They do not change what `serve` listens on.
- **PostgreSQL logging.** The compose file starts PostgreSQL with `log_checkpoints=off`, so checkpoint lines no longer bury the banner. To log them again, set `command: ["postgres"]` on the `postgres` service in a `docker-compose.override.yml`. An external database (`ARTEX_PG`) is not affected.
- **More variables reach the container.** v0.7.x's compose file passed only `ARTEX_PG` and `ARTEX_GOAL`. It now also passes `ARTEX_MCP_TOKEN`, `ARTEX_PROXY_AUTH`, `ARTEX_PROXY`, `ARTEX_CREDENTIAL_KEY` and `ARTEX_AGENT_SCOPE_AUTO_APPROVE` from your shell, so `VAR=... docker compose up -d` works for them, and unset or empty keeps each default. If your shell exports one of these for a native server, the container now gets it too; start compose with `env -u VAR` to keep the default. The values are fixed when the container is created, so run `docker compose up -d` after a change, not `docker compose restart`. Other variables still need `services.artex.environment` in a `docker-compose.override.yml`. See [Docker overrides](https://artex-cc.com/docs/configuration/#docker-overrides).
- Migration 0014 adds the `engagement_wrapup` table, one row of wrap-up state per engagement and window. It rewrites no rows.
- Upgrade every `serve` that shares the database. An older `serve` neither appends the wrap-up notice nor refuses new work at `hard`, so its agents keep working through a wrap-up.
- Web UI chat agents are denied `mcp-token` and `setup-token.json` like the other files ARTEX keeps in the data directory.

Coming from v0.7.1 or earlier, three changes from v0.7.2 still catch Docker users:

- **Proxy credentials.** The container's proxy listens on every container interface so the published port reaches it, so clients outside the container, the host included, must send the credentials in `/app/data/proxy-auth` (`http://artex:<password>@localhost:8788`). Tools inside the container use `http://127.0.0.1:8788` without them. There is no way back to an unauthenticated published proxy: `serve` refuses a non-loopback proxy address without `ARTEX_PROXY_AUTH`, and a loopback-only proxy is not reachable through the published port. The closest is to choose your own credentials once with `ARTEX_PROXY_AUTH=user:password docker compose up -d` and put them in your tools' proxy URL.
- **Scope approval.** Once an engagement's scope is restricted, an agent's scope widening waits as pending on the web UI's Scope tab. For unattended runs, start with `ARTEX_AGENT_SCOPE_AUTO_APPROVE=1 docker compose up -d` (the image runs `init` without `--agent-scope-auto-approve`), or set `"agent_scope_auto_approve": true` in `/app/data/.artex.json` and restart. Either reopens the scope-widening risk on purpose, and `serve` logs a warning.
- **Chat workspaces.** Each web UI chat conversation runs `claude` in `/app/data/chat-workspaces/<conversation id>/`, and its file tools cannot read the rest of the data directory, including `workspace/`. There is no way back. To give a conversation a file, copy it into that conversation's folder, for example `docker compose cp ./notes.txt artex:/app/data/chat-workspaces/<conversation id>/`. Docker always requires the web UI password, so the v0.7.2 note about `--auth` on a loopback server does not apply to it.

### Added
- The web UI shows a toast when intent claims are released early: a chat conversation's `claude` process exits, the conversation becomes limited or stuck, or an MCP session ends in any `serve` process on the same database. The toast names the holder, the number of claims and why, and links to the conversation or the graph. The server sends these as a new `claims_released` SSE event (`holder`, `count`, `reason`, `conversation_id`), and releases in another process, by a session end or another web server's runner, reach the web server through the existing change notifications.
- Each `--web` server checks once a minute for unrestored target changes that have had no live owner for longer than `ARTEX_UNOWNED_CHANGE_THRESHOLD` and sends a `change_unowned_over_threshold` SSE event (`change_id`, `target`, `resource`, `intent_id`, `unowned`, `unowned_since`, `threshold_minutes`) once each time a change crosses the threshold. Changes already over it when the server starts are not announced. The web UI shows it as a toast that links to the change's intent and stays up until closed or until the engagement data shows the change is no longer over the threshold, and the Dashboard shows a banner listing every change over the threshold, read from `GET /api/engagement`. Alerts are not stored. A change on a done or canceled intent can toast again after an unrelated update to that intent restarts its unowned window. Toasts now have a close button. See [Claim and change alerts](https://artex-cc.com/docs/web-ui/#claim-and-change-alerts).
- Engagements have a wrap-up state (`none`, `soft` or `hard`) that asks every agent to finish cleanly before a usage limit stops it or when the operator wants the run to end. It is kept in PostgreSQL as one row per window (`five_hour`, `seven_day`, `spend`, `budget`, `manual`), so every `serve` process on the database shares it, and the effective level is the highest among the active rows. Each server caches it for about five seconds. While it is `soft` or `hard`, every ARTEX tool result, errors included, ends with a short second text block naming the checklist: stop starting work, persist facts, findings and coverage, restore target changes or say why not, complete, cancel or release (with a resume note) each held intent, `log_activity` with action `wrapup`, then stop. At `hard`, `start_intent` (renewals included) and `add_intent` are refused; the checklist's tools keep working. `graph_overview` shows a `wrapup` block with the reason, window, utilization, `resets_at`, `expires_at`, the active windows and the checklist, and a `last_wrapup` block for a day after it ends, and `list_changes` reports each changed window under `wrapup`. The orchestration guide tells agents to follow the notice. See [Wrap-up](https://artex-cc.com/docs/hands-free/#wrap-up).
- The web UI Tasks page has **Wrap up now** and **Clear wrap-up**, backed by `GET` and `POST /api/wrapup` (`{"level": "soft" | "hard" | "none", "reason"}`, reason up to 500 characters), and a `wrapup_changed` event refreshes open pages. A wrap-up started there stays until cleared there, and clearing it ends every active window and keeps automatic sources from setting theirs again until their `resets_at`, or for 30 minutes.
- `request_wrapup {reason, level}` lets an agent start a wrap-up, which lasts two hours unless cleared and never lowers one someone else set. `clear_wrapup` ends only what agents requested and is refused while the operator or an automatic source has the engagement wrapping up.
- `ARTEX_WRAPUP=off` ignores automatic wrap-up signals; manual requests still work. It is read per process. Wrap-up is on by default and inert until something sets it. An automatic source's state ends at its `resets_at`, or 30 minutes after the last signal without one.
- `artex-cc wrapup signal --window five_hour --utilization 0.93 --resets-at <epoch>` sets or clears one automatic wrap-up window for the engagement in `--data`, over `--pg` or `ARTEX_PG`, and notifies running web UIs. It takes `--used-percentage` (0 to 100) in place of `--utilization`, `--level` to set a level directly, and the `seven_day`, `spend` and `budget` windows, so cost feeds can use it too. Without `--level`, utilization maps to `soft` at 0.85 (0.95 for `seven_day`) and to `hard` at 0.95, or at 1 for `spend` and `budget`, and anything below soft clears the window. `ARTEX_WRAPUP_SOFT`, `ARTEX_WRAPUP_WEEKLY_SOFT` and `ARTEX_WRAPUP_HARD` change the thresholds in the process that runs it. It never creates or migrates a database, refusing one whose schema does not match the binary, and finishes within 10 seconds. `--resets-at` may be at most 31 days ahead, and a past one counts as none. It prints nothing on success and does nothing under `ARTEX_WRAPUP=off`. Shell completion covers it. See [`wrapup signal` flags](https://artex-cc.com/docs/configuration/#wrapup-signal-flags).
- `examples/statusline/artex-wrapup-statusline.sh` is a Claude Code status line that feeds wrap-up from the `rate_limits` object interactive and `/loop` sessions receive, calling `wrapup signal` only when a window's `used_percentage` or `resets_at`, the data directory or the DSN changes, and retrying failures on the next update. Usage limits are account-wide, so each engagement on an account wraps up only if a status line feeds its data directory. See [Feeding wrap-up from the statusline](https://artex-cc.com/docs/hands-free/#feeding-wrap-up-from-the-statusline).
- The eval runner's scenarios take a `wrapup` block that sets a manual wrap-up partway through a run, and the scorecard reports how each instance followed the checklist. `scenarios/vulnapp-wrapup.yml` uses it.
- `serve --web` prints a short banner at every start with the URL to open, how to log in (the setup token and a `/setup#token=...` link that fills it in while no password is set), the MCP endpoint and where its bearer is, and the proxy address and where its credentials are. The setup page reads the token from that link.
- `artex-cc web-info --data DIR` prints the same banner from the data directory, for a server already running, for example `docker compose exec artex artex-cc web-info --data /app/data`. The Docker image puts `artex-cc` on `PATH`.

### Changed
- `docker-compose.yml` also passes `ARTEX_PROXY_AUTH`, `ARTEX_PROXY`, `ARTEX_CREDENTIAL_KEY` and `ARTEX_AGENT_SCOPE_AUTO_APPROVE` from the shell into the container, so `ARTEX_PROXY_AUTH=user:password docker compose up` works without an override file. Unset or empty, each keeps its default.
- When `ARTEX_PROXY_AUTH` differs from `proxy-auth` in the data directory, the banner and `web-info` say the proxy credentials come from `ARTEX_PROXY_AUTH` instead of pointing at the stale file.

## [0.7.2] - 2026-11-28

### Upgrade notes
- Web UI chat conversations now run `claude` in a working directory of their own, `chat-workspaces/<conversation id>/` in the data directory, instead of the data directory itself. Files a conversation writes land there, and it can no longer read the rest of the data directory, including the web UI's `workspace/`. Rotate the identity key with `artex-cc identity rotate` after upgrading; the MCP bearer token is replaced on every start.
- Migration 0011 adds a `try_timestamptz(text)` function, which reads a malformed `closed_at` or `released_at` in an intent's payload as missing. It rewrites no rows.
- `--proxy :8788` now listens on `127.0.0.1` only. To accept other machines or containers, pass an explicit address such as `0.0.0.0:8788` and set `ARTEX_PROXY_AUTH=user:password`; `serve` refuses a non-loopback proxy address without it. The Docker image does this itself and keeps generated credentials in `/app/data/proxy-auth`, so clients outside the container, including the host through the published port, must now send them.
- Migration 0012 relabels stored hints with origin `human` as `agent`, since only `add_hint` wrote that origin. Hints added in the web UI keep `web-ui`.
- Migration 0013 adds `pending`, `auto_approved` and `updated_at` columns to `task_scope` and `company_scope`. Existing scope entries stay enforced.
- Scope additions by agents that widen an already restricted scope now wait for approval on the web UI's Scope tab, unless the engagement opts in with `artex-cc init --agent-scope-auto-approve` or `serve` runs with `ARTEX_AGENT_SCOPE_AUTO_APPROVE=1`.
- With web login off (the loopback `--web` default), an agent with shell access on the same host can still call the REST API, for example to approve its own pending scope entries. Serve with `--auth` (or `ARTEX_AUTH=1`) to close that.

### Changed
- When an MCP session ends explicitly, its intent claims lapse at once, as the web UI runner already did for its conversations: an HTTP session ended with `DELETE`, or a stdio server's input reaching EOF. Claims held under an identity lapse too unless another live session uses that identity, or a client without a session (protocol 2026-07-28) used it within the lease. When claims lapse this way, the web UI graph refreshes, as it does for `release_intent`. Idle, dropped or swept sessions and a stdio server stopped by a signal keep their claims until the lease runs out. The check for other users of an identity is per `serve` process and counts only MCP requests, not proxy traffic, so clients sharing an identity should use one HTTP `serve` per engagement.

### Security
- Web UI chat agents no longer start in the data directory, and Claude Code's file tools are denied everything in it except the conversation's own workspace, so a conversation can no longer read the server's signing key, the MCP bearer configuration or other conversations' identity tokens through them. The agents still run as the server's OS user, so a shell tool an operator allows can still reach those files; see [Chat isolation](https://artex-cc.com/docs/web-ui/#chat-isolation).
- The recording proxy passed a bare `--proxy :port` straight to the listener, so the documented `:8788` listened on every interface without authentication. A bare port now binds `127.0.0.1`. A non-loopback address logs a warning and requires `ARTEX_PROXY_AUTH`: clients other than loopback get 407 unless they send those credentials as Basic `Proxy-Authorization`, which the proxy strips before forwarding or recording the request. `artex-cc init` and the `--proxy` help show `127.0.0.1:8788`.
- `add_hint` recorded every hint with origin `human`, and `graph_overview` told planners to incorporate all hints without showing where they came from, so text an agent added read as operator direction to every other agent. `add_hint` now records `agent` (or `agent:<identity>` for a verified caller), and `graph_overview` lists only web UI hints under `hints` and agent hints under `agent_hints`, each with its `origin`. Each list is its own `ack_hint` queue of up to 10, counted by `hints_active` and `agent_hints_active`, so agent hints cannot push operator hints out of view. Its description and the orchestration guide present agent hints as suggestions. `list_changes` includes the origin of each hint, and the web UI Tasks page lists agent hints separately.
- `add_task_scope` and `add_company_scope` let any agent widen the scope that `insert_assets`, the enrich tools, `traffic_replay` and `capture_command_output` enforce. An agent can still set the first host scope of an engagement, which only narrows it, but once the scope is restricted, an agent's new `company`, `root_domain`, `subdomain`, `ip` or `cidr` entry, and new domain, IP or CIDR lines for a company the scope already covers (from `add_company_scope` or `import_engagement`), are stored as pending and not enforced. The tools report them as `pending`. The operator approves or declines them on the new Scope tab of the web UI Tasks page, which can also add entries directly (`GET` and `POST /api/scope`, `POST /api/scope/{task|company}/{id}/approve`, `DELETE /api/scope/{task|company}/{id}`). `add_company_scope` returns `pending` in place of `skipped`, which was always 0.
- For unattended runs, `artex-cc init --agent-scope-auto-approve` (stored as `agent_scope_auto_approve` in `.artex.json`) or `ARTEX_AGENT_SCOPE_AUTO_APPROVE`, which overrides it either way, enforces an agent's scope widening at once, as before. Each such entry is still recorded as the agent's and marked `auto_approved`, shown as **auto-approved** on the Scope tab. This reopens the scope-widening risk on purpose, and `serve` logs a warning when it is on. `list_changes` now reports task scope entries (`scope`) and the scope lines of the companies the task names (`company_scope`) with their `source`, `pending` and `auto_approved`. See [Agent scope auto-approve](https://artex-cc.com/docs/web-ui/#agent-scope-auto-approve).

### Added
- The web UI graph drawer has a **Reopen** button for done or stopped intents and met goals, backed by `POST /api/nodes/{id}/reopen` with a required `reason` of up to 2000 characters. The node goes back to open with its claim cleared, and its old result and completer or canceler move into a payload `history` entry, which `node_detail` shows and `graph_overview` and `list_changes` leave out. Facts and findings the intent yielded are kept and marked `superseded_by_reopen`: the graph dims them, and the node drawer, findings list, `list_changes` and both reports mark them. A superseded node no longer counts as a goal's proof, so a met goal whose live proofs all came from reopened intents reopens too, and so does an achieved engagement when any goal reopens. Agents see `reopen_reason` in `graph_overview`, `list_changes` and in the JSON line `start_intent` appends until `complete_intent` or `cancel_intent` clears it. A reopened intent's unrestored target changes stay unowned in one window from when it closed until the next claim, which `max_unowned_seconds` then records; the close time is kept as `closed_at` in the payload until the intent closes again. See [Reopening work](https://artex-cc.com/docs/web-ui/#reopening-work).
- `ARTEX_COOKIE_SECURE` (`true` or `false`) overrides whether the web UI session cookie, and the cookie logout clears, carry `Secure`. Unset, they do when allowed hosts are set, as before. `false` sends the session cookie in cleartext over any plain-HTTP hop. A value that is not a boolean stops `serve` at startup. `X-Forwarded-Proto` is still not trusted. See [Behind a reverse proxy](https://artex-cc.com/docs/web-ui/#behind-a-reverse-proxy).
- The web UI runner reads `rate_limit_event` and `system/api_retry` lines and the `terminal_reason`, `api_error`, `api_error_status` and `api_error_type` fields of `result` lines from `claude`'s stream-json output. Each conversation keeps them in a new `health` object (rate limit status and per-window utilization, API retries, error terminal reason, error results in a row, refusal category, and the model `system/init` and assistant messages report next to the one requested), and the transcript gets `rate_limit` events when the limit status changes and `api_retry` events. The conversation header shows a usage meter and badges for these signals.
- A turn that ends on `usage_limit_reached` marks the conversation `limited` instead of `idle`, and it stays `limited` until the next message is sent. When a conversation becomes limited, or reaches three error results in a row, its intent claims end at once, as an exited one's do, while its `claude` process keeps running. See [the web UI guide](https://artex-cc.com/docs/web-ui/).
- `ack_hint` marks a hint consumed once an agent has acted on it, recording who consumed it, when and an optional note. `graph_overview` lists only active hints that have not expired, the first 10 oldest first (a reactivated hint queues from when it was reactivated), with a new `hints_active` count that the Dashboard shows as "N more"; before, it returned every hint on every call. Under `--require-identity`, `ack_hint` is refused without a verified identity, like the claim tools. `add_hint` and `POST /api/hints` take an optional `expires_at` (RFC 3339) after which the overview stops listing the hint. Hint text is capped at 10,000 bytes. The web UI's Hints tab, now backed by `GET /api/hints` (which flags `expired` hints by the database clock), shows consumed and expired hints with who consumed them and when, and its **Reactivate** button calls `POST /api/hints/{id}/reactivate` with an optional reason of up to 2000 characters. The web report lists every hint with its state; the Dashboard and Settings show only active ones. A reactivated hint is active again with no expiry, carries `reactivate_reason`, and keeps the undone consumption in a payload `history` entry. The orchestration guide tells agents to ack each hint after incorporating it. See [Hints](https://artex-cc.com/docs/web-ui/#hints).
- `release_intent {node_id, note}` hands a running intent back to open when an agent has to stop before finishing it, instead of canceling it or leaving the claim to lapse. Only the claim's holder (with the same `owner`) can release it, including its own lapsed claim nobody has taken over, in which case the unowned window runs on from the lapse. The note, up to 2000 characters, is kept as `resume_note` with `released_by` and `released_at`, shown in `graph_overview` and `list_changes`, and printed with `released_by` and `released_at` in the JSON line of every non-renewing `start_intent` until `complete_intent` or `cancel_intent` clears them, so a claimant can tell how old the note is; `node_detail` keeps the last five releases in the payload `history`. The release bumps the intent in `list_changes`, unlike a lapse, and its unrestored target changes are unowned from the release until the next claim. The orchestration guide tells agents to release rather than cancel an intent they cannot finish.

### Fixed
- The `traffic_get` description said a result could start with a REWRITTEN line for exchanges changed by proxy rewrite rules, but `serve` never sets rewrite rules, so no exchange is rewritten. That part is removed.
- `serve --proxy` exits with `failed to open traffic proxy` when it cannot listen on the address, typically because a second `--stdio` session's `serve` holds the same port. Before, it logged `traffic proxy failed` and kept running with the `traffic_*` tools registered against a proxy that never started. A proxy that stops with an error after startup now shuts `serve` down through its normal cleanup and exits non-zero. See [Troubleshooting](https://artex-cc.com/docs/troubleshooting/#serve-exits-with-failed-to-open-traffic-proxy) for running several sessions or engagements with a proxy.
- When the proxy failed to record an exchange, WebSocket or SSE stream, or an ingested external exchange, the server log carried its full URL, including userinfo, path tokens and query-string tokens, and server logs reach the web UI log page. The `exchange recorded` debug line did the same under `--debug`. These lines now log the host and a URL with the templated path (numeric, UUID, hex and long segments masked) and query keys only, and failures log the step alongside the error.

## [0.7.1] - 2026-11-28

### Upgrade notes
- Migration 0009 applies at the first start against an existing database. It recomputes target change journal baselines and changes nothing on databases that only ran released versions.
- Migration 0010 adds `target_changes.max_unowned_seconds` and `exploration_nodes.claim_renewed_at`, and sets `claim_renewed_at` on running claimed intents to their expiry minus the default 30 minute lease (never later than now). Other rows are not rewritten.
- At the first `serve` after upgrading, stored credential domains are lowercased once more in Go and rows that then collide are merged (see Fixed). If this pass fails, `serve` exits instead of starting.
- The traffic store's `host` index is replaced by a `(host, ts)` index, built synchronously at the first start after upgrading. On a large traffic store that start takes longer.
- `GET /api/tasks` reports the engagement's status (`open` or `achieved`) instead of `running` or the task row's status (`created`).

### Added
- `serve --allowed-host` (repeatable or comma-separated) and `ARTEX_ALLOWED_HOSTS` let ARTEX sit behind a reverse proxy on the same host. A listed host is accepted as the `Host` of a loopback request, which got 421 before, and as the `Origin` of a web UI write, which got 403 when the proxy rewrote `Host` to `localhost`. Matching ignores case; an entry without a port matches any port. `X-Forwarded-Host` is still not trusted, since a DNS-rebound page can set it. Setting allowed hosts forces web UI password login with `--web` and requires `ARTEX_MCP_TOKEN` without it, and `serve --stdio` refuses to start with them. See [Behind a reverse proxy](https://artex-cc.com/docs/web-ui/#behind-a-reverse-proxy).
- Unrestored target changes whose intent has no live claim (the claim lapsed, the intent was closed, or it has none) are marked `unowned` with `unowned_since` in `unrestored_target_changes`, and `graph_overview` and `list_changes` add a compact `unowned_target_changes` notice (count, up to 20 ids, the ids past the threshold and one action line). The notice drops a change once it is restored or a live claim owns it again, so it does not repeat for work already handled.
- `start_intent` that takes over a lapsed claim, or claims an open intent that already has changes, lists the unrestored changes on that intent with their baselines, backups and earlier failed attempts (at most 20, with backup and note cut to 300 characters), so the new holder inherits the cleanup. Its new `adopt_changes` argument moves unowned changes under the claimed intent; changes another live claim owns are refused.
- The journal records how long each change went without a live owner, and the report and the eval coordination scorecard flag changes past `ARTEX_UNOWNED_CHANGE_THRESHOLD` (whole minutes, default `10m`, two 5 minute `/loop` cycles), including changes restored after the fact.
- Recorded proxy traffic to an asset a running intent is anchored to renews that intent's live claim when exactly one holder has live claims on that host. It never revives a lapsed claim and never extends one more than a lease past when it would otherwise have expired, which is two leases after the holder's own last claim or renewal (by the renewing server's lease), so a dead holder's intent still reopens. Claims taken before migration 0010 get a renewal time derived from the default lease, and a claim without one is never renewed from traffic. At most one renewal query runs at a time. `record_target_change` still does not renew claims.
- When a web UI conversation's `claude` process exits, the runner ends that conversation's intent claims at once, so other agents can take its intents and changes over without waiting out the lease.

### Changed
- `set_goals`, `add_intent`, `record_target_change` and `record_target_restore` lock the engagement row with `FOR NO KEY UPDATE` instead of `FOR UPDATE`, so they still serialize with each other but no longer block concurrent inserts into tables that reference it, such as graph nodes and edges, activity and target changes.
- `complete_intent`, `cancel_intent` and `goal_met` append a warning naming any target changes still unrestored. They still succeed; the changes stay listed as unowned and in the report until restored.
- A `not_restored` result from `record_target_restore` now carries `baseline_backup`, `recorded_by`, `previous_observed` and `restore_attempts`, so a retry starts from what the recorder left.

### Fixed
- `traffic_hosts` scanned the whole exchanges table, and exact host lookups sorted every exchange of the host to return the newest few. A `(host, ts)` index replaces the `host` index. It is built once, synchronously, on the first start after upgrading, which delays that start on a large traffic store.
- Tampering hooks (`traffic/hookvm`) charged a `strings.ReplaceAll`, `bytes.ReplaceAll` or `regexp.ReplaceAllString` result against the memory budget only after building it, so a hook could exhaust process memory before the limit fired. Ranging over a body or collection was not charged at all, and `==` between a float and an integer truncated the float (`1.5 == 1` was true). Hooks are not reachable from any tool yet, so these upstream ARTEX fixes land before they are.
- `record_fact` rejects an `intent_id` that is not an intent of the active engagement. Before, an intent from another engagement got a `yields` edge filed under that other engagement. The fact and its edge are now written in one transaction, so a rejected `intent_id` leaves no fact behind.
- `report_finding` rejects an `intent_id` that is not an intent of the active engagement. Before, any node id got a `yields` edge, and an id that did not exist yet could fail with a confusing `ck_edge_noself` error.
- `import_engagement` kept the exporting database's `finding_id` in finding node payloads, so `graph_overview` listed finding ids that `merge_findings` and `dismiss_finding` did not recognize. Import now rewrites them to the imported findings' ids.
- `import_engagement` kept the exporting database's `asset_ids` in intent node payloads, so `graph_overview`, `list_changes` and `node_detail` showed asset ids that did not match the imported assets. Import now rewrites them to the imported assets' ids and drops ids of assets that were not exported, as it already did for anchors.
- `traffic_search` returned nothing for a `host` given as `host:port` or a URL, the forms its description advertises, because recorded rows store the hostname without the port. Those forms now match the host exactly (ignoring case) and the port against the recorded URL, including captures of default ports (`:80`, `:443`) and WebSockets (`ws://`, `wss://`) whose URLs omit the port. A URL without a port matches the host on any port, and a bare name still matches as a substring. The same applies to the host filter in the web UI traffic list and HAR export.
- Body search missed request and response bodies the proxy captured with `Content-Encoding` gzip, deflate or br, since it stores bodies as they crossed the wire. The decoded text (bounded to the index limit) is now indexed, and `traffic_get` shows the decoded body of such responses. Stored bytes are unchanged. Captures recorded before this release, and traffic added by HAR import or external ingest, are not decoded.
- Deleting traffic for a host whose name sanitizes to one of the store's own directories (`_index`, `_blobs`, `_ca`, `_delete_staging`) or to `.`/`..` could move that directory out of the store. Only the host's rows are deleted now.
- A company linked to an engagement through `tasks.company_id` (set by `import_engagement` from an export's top-level `company_id`) now fails closed like a `company` scope entry when it has no domain, IP or CIDR lines. Before, it contributed no rules, so an engagement with no other scope entries still allowed every target.
- Two concurrent `prove_goal` calls that each used the other's goal as evidence could deadlock, and PostgreSQL aborted one with "deadlock detected". When the evidence is itself a goal, `prove_goal` now locks it together with the goal being proved, in id order.
- `list_engagements` reports the same `open` or `achieved` status as `engagement_status` and `graph_overview`, instead of `created` for every engagement not yet completed. `engagement_status` returns an error for an engagement whose exploration no longer exists, instead of an empty status.
- Migration 0007 lowercased credential domains with PostgreSQL `lower()`, which under a C or POSIX ctype folds only ASCII letters, so a domain with non-ASCII capitals (`ÉXAMPLE.com`) could be stored apart from the form new writes use (`éxample.com`). At the first `serve` after upgrading, stored credential domains are lowercased once more in Go and rows that then collide are merged with 0007's rules. Passwords are copied as stored, never decrypted. If this pass fails, `serve` exits instead of starting.
- The live demo's Tools page listed 60 tools with stale descriptions and parameters, missing `list_changes`, `record_target_change` and `record_target_restore`. Its fixture is regenerated from the tool catalog, and `go test ./api` now fails when it drifts (`go test ./api -run TestDemoToolsFixture -update-demo-fixture` rewrites it).
- `GET /api/tasks`, and so the web UI task badge, reported `running` or the task row's `created` status whatever the engagement's progress. It now reports the same status as `engagement_status`, and the badge shows open, achieved and failed.
- The `start_intent` description said "1 minutes" when `ARTEX_INTENT_LEASE` was one minute.
- Eval runner: expected finding types are matched through the same vulnerability class normalization the product uses, so `privilege_escalation` matches a recorded `privilege-escalation`. A takeover is also counted when the killed instance's lease lapsed shortly before the kill and another instance reclaimed the intent.
- Migration 0009 recomputes target change journal baselines per target and resource. Databases that ran unreleased main between migrations 0005 and 0008 could keep a POSIX path's baseline from another path differing only in case (`/srv/App.conf` for `/srv/app.conf`), since 0008 only rebuilt the index. This only affects dev and eval databases; on others the migration changes nothing.

### Security
- The SOCKS5 listener offered username/password to any client and accepted any credentials, so a non-loopback client got past the loopback-only rule for no-auth by offering method `0x02`. Both methods are now accepted from loopback clients only. The listener is not started by `serve` today, so this closes the gap before it is wired up.
- Bumped `github.com/andybalholm/brotli` to v1.3.0 for GO-2026-6888, reachable through traffic replay and HAR import.
- DSN redaction (`artex-cc init` output) masked `password` but not `sslpassword`, the client key passphrase, so it could still reach `docker logs`. `sslpassword` is now shown as `***` in both URL query and key=value form.
- The web UI session cookie now carries `Secure` when the request arrived over TLS or allowed hosts are set, since behind a reverse proxy ARTEX sees plain HTTP. Plain-HTTP loopback use without allowed hosts is unchanged, so a reverse proxy in front of ARTEX must serve HTTPS for login to work.
- The web UI's data directory store (settings, auth, conversations), the permission-tightening walk and the traffic blob sweep now run inside an `os.Root`, so a symlink in the data or traffic directory, or one swapped in mid-walk, can no longer redirect a read, write, chmod or delete outside it.

## [0.7.0] - 2026-11-26

### Upgrade notes
- Migrations 0004 through 0008 apply at the first start against an existing database. 0006 reopens met goals whose only proofs are dismissed or merged findings. 0007 rewrites stored credential domains to their normalized form (trimmed, lowercased, one trailing dot dropped) and merges rows that then collide (same task, domain and username). 0008 rebuilds the target change journal's live-change index so POSIX paths match case-sensitively.
- At the first `serve` after upgrading, asset URLs are normalized once: userinfo is stripped and saved as an `asset_url` credential, and scheme, host case and default ports are normalized. Load `ARTEX_CREDENTIAL_KEY` as usual before that start. If this backfill fails, `serve` exits instead of starting.
- The web UI workspace is now rooted at `<data>/workspace` instead of the data directory itself. Nothing is moved: files you kept at the top of the data directory no longer show in the workspace pane until you move them into `workspace/`. The chat agent still runs with the data directory as its working directory, so files it writes there do not appear in the workspace pane either.
- At the first `serve` or `init` after upgrading, in a data directory an earlier ARTEX version already used, group and other access is removed once from the files and directories ARTEX owns there (see Security). This rewrites their modes, so it also clears a setgid bit on those directories. Run `init` and `serve` as the same user; a walk that cannot change an entry logs a warning and is retried at the next start.
- A request arriving on a loopback address with a Host other than `localhost` or a loopback IP gets 421, and a browser write (POST, PUT, PATCH, DELETE) whose `Origin` does not match the Host, or whose `Sec-Fetch-Site` is `cross-site` or `same-site`, gets 403. A reverse proxy on the same host that forwards the public Host hits the first; one that rewrites Host to `localhost` hits the second for web UI writes. There is no allow-list; see [Troubleshooting](https://artex-cc.com/docs/troubleshooting/) and reach the server on a non-loopback address instead.
- The REST API no longer sends `Access-Control-Allow-Origin: *`. Browser pages on another origin, including another port on localhost, can no longer call it. Responses also carry `X-Frame-Options: DENY`, so the web UI cannot be embedded in a frame.
- Setting the first web UI password needs a one-time setup token that the server prints to its logs at startup (`docker compose logs artex` for the Docker image). Scripts calling `POST /api/auth/init` must send it as `setup_token`.
- `artex-cc init` prints the DSN password as `***` in the MCP config snippet and in `--dry-run --format json`. Substitute the real password, or pass the DSN via `ARTEX_PG`.
- `docker-compose.yml` now builds the default `ARTEX_PG` from `POSTGRES_USER`, `POSTGRES_PASSWORD` and `POSTGRES_DB`. A password with characters that are special in a URL (`@`, `:`, `/`, `?`, `#`, `%`) must be URL-encoded, or set `ARTEX_PG` yourself.
- Company scope is now enforced. An engagement scoped only by `company` entries goes from allowing every target to allowing only those companies' domain, IP and CIDR lines, and a `company` entry whose company has none of those lines fails closed. Add the missing lines with `add_company_scope`.
- Company scope lines written as `*.example.com` now match subdomains only, never the apex. A `*` anywhere other than a leading `*.` is rejected, as is a wildcard `root_domain` task scope entry.
- `engagement_status` reports `open` or `achieved` instead of always `active`.
- `complete_intent` and `cancel_intent` on an open intent now claim it first, so they need a claim holder (session, identity or `owner`) and fail if another holder claimed it. `add_intent` skips an intent that duplicates an open or running one, returning 0 in its `ids` slot.
- `record_fact`, `report_finding` and `record_coverage` take an optional `owner`. Clients that claim only with `owner` (no session or identity, as on MCP protocol 2026-07-28) should pass the same `owner` so recording results renews their claims.
- Eval harness only: the eval Postgres in `eval/docker-compose.yml` is now published on `127.0.0.1:5433`, and the eval runner's default DSN uses that port.

### Added
- Target change journal (migration 0005). `record_target_change` records a change to a target (target, resource, kind, original fingerprint, backup, intent) before it is made; when another unrestored change on the same target and resource exists, it returns a warning naming who recorded it and the baseline, the first recorded original fingerprint, which is what to restore to. `record_target_restore` takes change ids and the fingerprint observed after restoring, and marks changes restored only on an exact match with the baseline; a mismatch is recorded as a failed attempt. `graph_overview` and `list_changes` list `unrestored_target_changes`, `generate_report` has a Target changes section, and engagement export and import carry the journal. The orchestration guide tells agents to record changes before making them and never to report a host restored while unrestored changes remain.
- CI runs `govulncheck` against the module on every push and pull request.
- Eval runner: each instance gets its own temp directory (`transcripts-<scenario>-<timestamp>/tmp-instance-<i>`, set as `TMPDIR`, `TMP` and `TEMP`), every prompt tells agents to keep scratch files there instead of `/tmp`, and each scorecard run records `temp_dir` and a `scratch` section listing the files left behind, flagging any holding a PEM private key.
- Eval runner: the coordination scorecard adds `unclaimed_work` (per instance work done while holding no live claim, and intents finished without being claimed) and `concurrent_intent_work` (pairs of instances whose work on one intent overlaps). Canceling an unclaimed intent the instance created itself is listed as `own_duplicate_cancels`, not as an unclaimed finish.
- Eval runner: the claim replay models implicit claim renewal when the server supports it, reported as `implicit_renewal` and `implicit_renewals`.
- Eval runner: the Winforge three-track target and the `winforge-multitrack.yml` scenario.

### Changed
- A claim on a running intent renews when its holder records results against it: `record_fact`, `report_finding` with `intent_id`, and `record_coverage` with the new `intent_id` argument extend the lease. Only the holder renews, a claim with more than half its lease left is not rewritten, and a lapsed claim nobody has taken over is revived. The three tools also take `owner` and renew the claims of the holder it resolves to, exactly as `start_intent` resolves it, so a client that claimed with `owner` and has no session or identity (MCP HTTP protocol 2026-07-28), or a subagent that claimed with its own `owner` inside a session, is renewed as that holder. Without `owner` they renew the session's or identity's claims and those of every `owner` within it.
- `complete_intent` and `cancel_intent` on an open intent now claim it first and then close it, refusing if another holder got there first, and record the closer's holder label as `completed_by` or `cancelled_by`. Completing an intent that was never started also returns a reminder to call `start_intent` before working an intent. Closing an open intent now needs a claim holder (session, identity or `owner`).
- `add_intent` serializes per engagement and skips an intent whose normalized summary and `asset_ids` match an open or running intent, returning it in `skipped` with its `existing_id` (its slot in `ids` is 0). It also lists up to ten unclaimed `open_intents` so agents can pick up existing work. An unknown `asset_id` is a per-item error.

### Fixed
- Importing an export failed with a not-null violation on `technologies` for any HTTP service asset without detected technologies, since export omits the empty list. Imported assets now default to an empty list.
- The MCP server reported version `0.1.0` to clients in every release. It now reports the binary's version (`dev` for local builds).
- Company scope was never enforced. Scope checks only read the company in `tasks.company_id`, which engagements created by `init` never set, and ignored `add_task_scope` entries of kind `company`, so the domain, IP and CIDR lines recorded with `add_company_scope` restricted nothing, and an engagement whose only scope entries were companies allowed every target. Each `company` entry now contributes its company's domain, IP and CIDR lines to `check_scope`, to the tools that enforce scope and to the `in_scope` rules plugins receive. A `company` entry whose company has no domain, IP or CIDR lines fails closed: targets that match no other scope entry are refused with a reason naming the company and `add_company_scope`, instead of the engagement falling back to allowing everything.
- The `add_task_scope` description called task scope "coverage scope, not enforced", but it is what `insert_assets`, the enrich tools, `traffic_replay` and `capture_command_output` check targets against. The description and the hands-free docs now say so, including that a task with no domain, IP, CIDR or company scope lines allows every target (so the first entry narrows scope and later ones widen it), that `icp` and `keyword` entries are not matched against targets, and that `add_company_scope` alone does not change what is in scope.
- Company scope lines written as `*.example.com` matched no host. They now match subdomains only (`a.example.com`, `a.b.example.com`), never the apex `example.com`, which must be listed separately to be in scope. A `*` anywhere other than a leading `*.` is rejected, as is a wildcard `root_domain` task scope entry.
- `export_engagement` failed with "converting NULL to string is unsupported" for any engagement with scope entries, and exports did not carry companies: a `company` scope entry lost its company, and the company's scope lines, the engagement's company and asset company links were not exported at all. Exports now include a `companies` list (each referenced company with its scope lines), a top-level `company_id`, and `company_id` on `company` scope entries and assets. Import gets or creates each company by name, adds its scope lines, and links the new engagement, its `company` scope entries and its assets to it; an asset already linked to a company keeps that link. Exports without `companies`, such as those from v0.6.1, import as before. The export format version stays 1.
- Importing an engagement export dropped each finding's `merged_into`, so merged findings came back live (merged into nothing) while their graph nodes stayed dismissed, and `merge_findings` and goal proofs treated them as live. Import now remaps `merged_into` to the new finding ids. Exports that lack the field import as before, with no finding merged.
- A goal marked met by `prove_goal` stayed met after its proving finding was dismissed. Dismissing a finding now removes its `proves` edges and reopens any goal left without another proof from a live finding or fact. Merging findings moves the secondary's `proves` edges to the primary, so the goal stays met. Concurrent dismissals of a goal's last proofs no longer leave it met, and `prove_goal` refuses a dismissed or merged finding. For databases that already hold such goals, migration 0006 moves the `proves` edges of merged findings to the live finding at the end of their merge chain, deletes those of dismissed findings and merged ones with no live root, and reopens each met goal left without a live proof.
- Two agents merging the same findings into each other at once could leave both findings merged and neither live, reopening the goal they proved. `merge_findings` now locks the findings and the primary's merge chain in a fixed order, follows an already merged `primary_id` to the live finding it points to (returned as `id`, with `requested_primary_id`), refuses a dismissed primary, and skips secondaries that are already merged or dismissed, listing them in `skipped`. The `dismiss_finding` description now points duplicates to `merge_findings`.
- Two concurrent `merge_findings` calls whose secondaries proved the same goals in opposite order could deadlock, and so could `merge_findings` racing `prove_goal` on one of its secondaries; PostgreSQL aborted one call with "deadlock detected". A merge now locks the nodes of all its secondaries and then every goal they prove, each in id order, before changing anything, which matches the order `prove_goal` and `dismiss_finding` use.
- Asset URLs kept any `user:pass@` userinfo, so credentials surfaced in the graph, web UI and reports, and URLs differing only in scheme or host case or a default port (`:80` for http, `:443` for https) were stored as separate assets. URLs are now stored without userinfo (including a password containing a raw `/`, `?` or `#`), with a lowercase scheme and host and no default port; path, query and a Unicode host are kept as given, and `url==` and `url!=` filters match the same normalized form. Userinfo is recorded as a task credential for the host with source `asset_url` (migration 0004; percent-decoded; a username without a password is kept), and never replaces an existing credential for the same host and username. Importing an engagement export captures userinfo from its asset URLs the same way, after the exported credentials, so an exported credential for the same host and username is kept. Tool errors that echo an asset URL no longer include its userinfo. Asset URLs stored before this are rewritten once when `serve` starts, after the credential key is loaded, and their userinfo is recorded as an `asset_url` credential for each of the asset's tasks. A URL whose normalized form already belongs to another asset only has its userinfo stripped, and is left unchanged when that also collides; such assets are not merged. `serve` exits if this rewrite fails.
- Credential domains were stored with their original case, so `Example.com` and `example.com` were separate credentials. Saved and imported credential domains are now normalized (trimmed, lowercased, one trailing dot dropped). Migration 0007 rewrites existing rows the same way and merges rows that then collide: the most recently updated row keeps its password and source (taking the newest non-empty password if its own is empty, copied without decryption), and every distinct note is kept.
- The target change journal folded case on the whole resource, so `/srv/App.conf` and `/srv/app.conf` on a Linux host shared one baseline and restoring one marked the other restored. Targets still match ignoring case, but resources now do only when they are Windows paths or registry keys (a drive letter, a UNC or other backslash path, or an `HKLM`, `HKCU`, `HKCR`, `HKU`, `HKCC` or `HKEY_` key); POSIX paths and other resources match exactly. Migration 0008 rebuilds the live-change index with the new key.
- `engagement_status` always reported `"status": "active"`, even after `goal_met`, because `graph_overview` never loaded the engagement status. `graph_overview` now returns `task.status` from the exploration, and `engagement_status` reports it: `open`, or `achieved` once `goal_met` has run.
- `artex-cc init --data DIR` failed with "failed to save config" when `DIR` did not exist, after it had already created the engagement in PostgreSQL, leaving an orphan engagement behind. `init` now creates a missing data directory 0711, as `serve` does, and generates the proxy CA before creating the engagement, once PostgreSQL is reachable. If writing `.artex.json` still fails, the new engagement is deleted again.
- With `serve --proxy 127.0.0.1:0` (as in the Docker stdio config), plugins received `config.proxy.url` as `http://127.0.0.1:0`, so their traffic never reached the recording proxy. Request replay and the startup log used the same address. A port of 0 is now resolved to the port the proxy actually listens on before anything reports it.
- Opening the store (`serve` or any CLI command) skips re-running `schema.sql` when the database already has the same schema, so starting a server or CLI against a database another server is using no longer risks `deadlock detected` errors in either one.
- `docker-compose.yml` built the default `ARTEX_PG` with a hardcoded `ccartex:ccartex` login, so overriding `POSTGRES_PASSWORD` (or `POSTGRES_USER`/`POSTGRES_DB`) left ARTEX unable to connect. The default DSN now uses the same variables and defaults as the postgres service.
- Web UI chat: a message sent just as a conversation's Claude process exits now starts a new process once the old one has saved its final status, instead of failing with a 500 "file already closed" or having the new process's status overwritten with idle.
- The web Graph page crashed with "Cannot read properties of null" on an engagement with no edges yet, because `GET /api/graph` returned `null` for empty `nodes` or `edges`; both are now always arrays.
- `POST /api/hints` (the web UI's Add hint) returned 500 because it stored hints in the `open` state, which the database rejects; it now stores them `active`, the same as `add_hint`.
- The eval harness Postgres in `eval/docker-compose.yml` published no port, so the eval README's Quick start and the eval runner's default DSN (`localhost:5432`) could not reach it. It is now published on `127.0.0.1:5433`, which stays clear of the dev stack's Postgres on 5432, and the README and the runner's default DSN use that port.
- Eval runner: an instance's `cost_usd` is taken from its last `result` line, which is the session's running total, instead of summing every `result` line.

### Security
- The REST API answered every origin with `Access-Control-Allow-Origin: *` and decoded JSON whatever the Content-Type, so with auth off (the default on a loopback `--web` listener) any web page open in the operator's browser could read and change the engagement, credentials and MCP server entries. The wildcard CORS headers are gone, and POST, PUT, PATCH and DELETE requests are refused with 403 when `Sec-Fetch-Site` is `cross-site` or `same-site` or `Origin` does not match the request's Host. This also covers other ports on localhost, which a `SameSite=Lax` session cookie does not. Requests without either header (CLI and MCP clients) are unaffected.
- A loopback listener accepted any Host header, so a DNS-rebinding page could reach it as same-origin. Requests that arrive on a loopback address, including a `0.0.0.0` listener reached through `127.0.0.1`, are now refused with 421 unless their Host is `localhost` or a loopback IP. Connections on other addresses are unaffected, so remote access by hostname keeps working.
- Anyone who reached a fresh server before the operator, including a DNS-rebinding page on a Docker container whose published port hides whether the client is local, could set the first web UI password. While no password is set, the server now prints a one-time setup token and the setup URL to its logs at startup, and `POST /api/auth/init` returns 403 unless the request carries that token as `setup_token`. The setup screen asks for it. The token lives only in memory and is discarded once the password is set.
- Every HTTP response, including the web UI and `/mcp`, carries `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Content-Security-Policy: frame-ancestors 'none'` and `Referrer-Policy: no-referrer`.
- The web UI workspace (`/api/workspace`) was rooted at the data directory itself, so anyone who could reach the API (with auth off, the default on a loopback listener) could read, overwrite or delete ARTEX's own secrets there: `auth.json` (password hash and session key), `identity.key`, `owner-label.key`, `mcp-config.json` (the `/mcp` bearer token), `chat-mcp/`, `mcp_servers.json` and the proxy CA key under `traffic/_ca`. The workspace now has its own root, `workspace/` in the data directory, created 0700, with new files 0600 and folders 0700. Paths that leave it, including through a symlink that resolves outside it, are refused with 400. Nothing is moved on upgrade, since the data directory gives no reliable way to tell your files from ARTEX's own: the new workspace starts empty, and files you kept at the top of the data directory stay there until you move them into `workspace/`.
- Files in the data directory were world-readable: `auth.json` (password hash and session key), `mcp_servers.json` (server env values such as API keys), chat conversations and their event logs, approvals, intercept rules, LLM settings, agent presets, skills and `.artex.json` were written 0644 in 0755 directories. They are now written 0600 in 0700 directories. Captured traffic blobs, the traffic index directory and saved evidence, which can hold credentials and session tokens, are owner-only too. When `serve` has to create the data directory it creates it 0711, so other users can still reach the public CA certificate in `traffic/_ca` without listing anything else; an existing data directory keeps its mode. At the first startup after upgrading, `serve` or `init` removes group and other access from the files and directories ARTEX writes in the data directory (`.artex.json`, `identity.key`, `owner-label.key`, `auth.json`, `mcp_servers.json`, `mcp-config.json`, `approvals.json`, `intercept_rules.json`, `chat-mcp/`, `conversations/`, `settings/`, `agents/`, `skills/`, `workspace/` and `evidence/`), skipping symlinks and leaving everything else in the directory alone, then writes `.perms-tightened` so later starts skip the walk. This only happens when the directory already holds one of the files only ARTEX writes there (`.artex.json`, `identity.key`, `owner-label.key`, `auth.json`, `mcp_servers.json`, `mcp-config.json`, `approvals.json`, `intercept_rules.json` or `chat-mcp/`). A fresh data directory, such as a project or home directory used with the default `--data .`, just gets the marker, so its own `workspace/`, `skills/` or `evidence/` keeps its permissions. A walk that cannot reach or restrict an entry logs a warning and is retried at the next start. `traffic/` tightens its own tree once (including host directories captured by older versions, but not `_ca`). The eval runner writes `mcp.json` (which holds the PostgreSQL DSN), its engagement config, transcripts, `server.log` and `coordination.txt` 0600 and creates the transcripts directory 0700.
- `artex-cc init` printed the PostgreSQL DSN, password included, in the MCP config snippet and in `--dry-run --format json`, so in Docker the password ended up in `docker logs`. The password is now shown as `***` with a note to substitute it or pass it via `ARTEX_PG`; DSNs without a password print unchanged.
- Bumped `github.com/gorilla/websocket` to v1.5.4-0.20240701034025-d67f41855da4 (GO-2026-6278, reached through the recording proxy) and `github.com/klauspost/compress` to v1.20.2 (GO-2026-6865).

## [0.6.1] - 2026-11-25

### Added
- `serve --require-identity` (or `ARTEX_REQUIRE_IDENTITY=1`), off by default, makes `start_intent`, `complete_intent` and `cancel_intent` refuse callers without a verified `X-Artex-Identity`, whatever session or `owner` they have, with an error pointing at `artex-cc identity issue`. `list_changes` returns `claims_error` instead of `my_claims` for such callers; other tools are unaffected. `start_intent`'s description and the orchestration guide state the requirement when it is on. It applies to HTTP only: `serve --stdio` with it set exits at startup, and an `ARTEX_REQUIRE_IDENTITY` value that is not a boolean is a startup error. The eval runner clears an inherited value for the servers it starts in its anonymous modes (stdio and `--identity=false`).
- The web UI Dashboard's Active Intents card shows who holds each running intent's claim and how long it has left (`chat/<conversation id>` names shortened, full name on hover), and lists intents whose claim lapsed with a "claim lapsed" hint naming the previous holder.
- Eval runner: `--env KEY=VALUE` (repeatable) adds variables to every Claude instance's environment.

### Changed
- A request whose `X-Artex-Identity` fails to verify gets HTTP 400 instead of 401, with the same reason in the body. Claude Code reads a 401 as an OAuth challenge and hid the reason behind a Dynamic Client Registration error; a 403 would have cached the server as needing authentication. Bearer token failures still get 401.
- Each rejected identity logs one warning with the reason (`malformed`, `bad_signature`, `expired`, `unknown_key` or `header`), the claimed name and key ID from the unverified token, and the remote address. The token is never logged.

### Fixed
- Eval runner: scenario `scope` entries are now registered with kinds the store accepts (`cidr`, `ip`, or `subdomain` for an exact host), and a run stops if any entry fails to apply. Previously scope was silently not applied.

## [0.6.0] - 2026-11-25

### Added
- HTTP MCP clients can send an `X-Artex-Identity` token signed with the data directory's `identity.key`, on both `--web` and plain `--listen`. A verified identity holds claims as `id:<name>` (or `id:<name>/owner:<x>` with `owner`), independent of the MCP session, so it keeps its claims across reconnects, server restarts and protocol eras, and needs no `owner` on protocol 2026-07-28. A header that fails to verify (malformed, forged, expired, or from another data directory or a rotated key) gets HTTP 401 after bearer auth. Requests without the header behave as before.
- `list_sessions` returns an `identities` array (`name`, `self`, `last_active`) of identities that made requests to this server process within the claim lease, so clients on protocol 2026-07-28 show up.
- `artex-cc identity issue` prints a signed `X-Artex-Identity` token for an HTTP MCP client (`--format token|header|claude-json`, `--ttl` default 7d, max 30d), offline from the data directory's `identity.key`. Names under `chat/` and `eval/` are refused.
- `artex-cc identity rotate` replaces `identity.key` atomically, revoking every token issued from that data directory.
- `artex-cc identity show` prints the current key ID, or decodes a token (argument or `-` for stdin) and reports its name, key ID, issue and expiry times and whether it verifies, without printing the token.
- Shell completion for the `identity` subcommands.
- Eval runner: with `--transport http`, each instance gets its own `X-Artex-Identity` named `eval/<run>/i<n>`, minted per run with a TTL of the scenario timeout plus the lease and written only to that instance's 0600 MCP config in the temporary data directory. Prompts no longer ask HTTP instances to pick an `owner`. `--identity=false` keeps the anonymous owner path. The coordination scorecard parses identity holder labels, lists each instance's `holders`, attributes unhandled conflicts to the holding instance, and counts `holder_mismatches`.

### Changed
- Claims held by an identity are labeled with the identity name in `claimed_by`, `list_changes`, claim errors and exports (`<name>/h-...` when `owner` subdivides it). Anonymous holders keep their hashed labels.
- The MCP HTTP transport's logs redact anything shaped like an identity token.
- `serve` over HTTP (`--web` or `--listen`) loads or creates `identity.key` in the data directory at startup and exits if it cannot; stdio is unaffected.
- Web UI chat conversations hold claims as the identity `chat/<conversation id>`, minted from `identity.key` each time a conversation starts or resumes, so labels show that name and a resumed conversation keeps its claims across a server restart. This replaces the in-memory `X-Artex-Conversation` signer; a request still sending `X-Artex-Conversation` gets HTTP 400 telling the caller to start a new conversation.

## [0.5.1] - 2026-11-25

### Added
- Web UI chat conversations hold intent claims automatically through a server-signed per-conversation identity, so their first `start_intent` succeeds without an `owner` argument and separate conversations never share claims.
- Eval runner: `--instances`, `--transport stdio|http`, `--kill-after` and `--lease` run several Claude instances on one engagement, save each instance's transcript, and score coordination (claims, conflicts, duplicates, takeover) in the scorecard and `coordination.txt`.

### Changed
- `set_goals` sets goals once per engagement: concurrent calls serialize, later calls return `existing_goals` instead of adding more unless `append: true`, and goals matching an existing one are skipped. The response is now always JSON.
- `possible_duplicates` is scoped to the engagement and matches findings on a normalized vulnerability class (with aliases such as BOLA and IDOR), excluding dismissed and merged findings, and returns `{id, vulnclass, severity, summary}` entries.
- The orchestration guide tells parallel agents to adopt existing goals, check for duplicate findings before reporting, and poll `list_changes` instead of sleeping when every open intent is claimed.
- `serve --listen` without `--web` refuses to start on a non-loopback address (anything other than `localhost`, `127.0.0.0/8` or `::1`, including `:9400` and `0.0.0.0`) unless `ARTEX_MCP_TOKEN` is set, and then requires it as a bearer token on `/mcp`. Previously such a listener exposed every tool without authentication. Loopback listeners are unchanged, and honor `ARTEX_MCP_TOKEN` when it is set.
- `list_sessions` returns each session's hashed holder `label` and a `self` flag instead of its raw session ID.
- Claim holder labels are keyed with a random secret stored in `owner-label.key` in the data directory (created on first start, mode 0600), so processes sharing a data directory show the same labels. Labels shown before this change no longer match.

### Fixed
- Any MCP client could read other clients' session IDs from `list_sessions` and replay one as `Mcp-Session-Id` to complete or cancel intents claimed by that session.
- A low-entropy `owner` could be recovered from its claim label by guessing, since the label was an unkeyed hash.
- Session register and unregister debug logs, which reach `docker logs` and the web Logs page, carried raw session IDs; they now log the holder label.
- The MCP HTTP transport's own logs (rejected GETs, expired session sweeps, sampling responses, stream resume and event purge failures, session termination failures) carried raw session IDs; they now log the holder label. With `--web` these logs also reach the web Logs page.

## [0.5.0] - 2026-11-25

### Added
- Exec plugins can return `assets`, `facts` and `findings`, persisted through `insert_assets`, `record_fact` and `report_finding` with scope enforcement, and each invocation receives the active engagement, its scope, the data directory and the recording proxy address.
- Example plugin `examples/plugins/httpprobe.py` and a [Plugins](https://artex-cc.com/docs/plugins/) docs page.
- Intent claiming: `start_intent` takes a renewable 30-minute lease for the calling session or `owner`, other holders are refused until it expires, and `graph_overview` shows hashed holder labels. `cancel_intent` and `complete_intent` respect live claims.
- `list_changes` tool for polling new and updated findings, facts, intents, goals, hints and assets since a cursor, plus the caller's held claims; `graph_overview` returns a starting `changes_cursor`.
- Cross-process change notifications over PostgreSQL LISTEN/NOTIFY, so `serve --web` shows changes made by other artex-cc processes on the same database.
- Orchestration guide and hands-free docs cover running several agents on one engagement.
- `ARTEX_INTENT_LEASE` sets the claim lease in whole minutes (default 30m), for tests and evals that need claims to lapse quickly.

### Changed
- Plugin limits: 8 MiB stdout, 500 structured items per result, 1 minute to persist results, 4 KiB of error text.
- Web UI refreshes the views each mutating tool affects (including intent and plugin tools) and coalesces bursts of changes into one refresh per event type. The "Data refreshed" toast is gone.
- Migrations add `exploration_nodes.claim_expires_at` and `findings.updated_at`. Intents already running before the upgrade have no lease and are immediately claimable.

### Fixed
- Data races on the MCP server's active engagement during `switch_engagement`.
- Plugin results after `switch_engagement` were written into the startup engagement.
- The example plugin probed `file://` and `ftp://` URLs on in-scope hosts.
- Web UI: the Dashboard's Assets card showed the fact count, and active intents showed `Intent #N` instead of their summary.

### Removed
- Retired Go Report Card badge from the README.

## [0.4.1] - 2026-11-24

### Added
- `artex-cc tools [--json]` prints the MCP tool catalog (name, category, description, input schema, read-only and proxy-only flags) without a database.
- Project site at https://artex-cc.com: docs, evals, changelog, a blog, a tool reference generated from `artex-cc tools --json`, and a static live demo of the web UI at `/demo/`.
- Homebrew cask: releases publish `artex-cc` to `SREsAreHumanToo/homebrew-tap`. Install with `brew install --cask sresarehumantoo/tap/artex-cc` on macOS or Linux (Homebrew 7.0.11 or later).
- Docker image ships a pentest tooling layer (nmap, impacket, evil-winrm, nuclei, ffuf and more); opt out with `--build-arg PENTEST_TOOLS=0`.
- Eval runner: `--target`, `--model`, `--mcp-config` and `--skip-health` flags, and TCP health checks for non-HTTP targets.

### Changed
- `artex-cc` is the command name throughout the CLI help, init output and docs. Shell completions now register for `artex-cc` (they targeted `artex`, so they never attached to the installed binary).
- README trimmed to an overview; full documentation moved to https://artex-cc.com.

### Fixed
- `insert_assets` failed with a NOT NULL violation when re-inserting a known HTTP service with no technologies.
- Web UI: the Report page crashed on activity entries without a summary, and Activity search crashed on entries without a tool or worker.
- Web UI: doubled page titles on several pages, and the command palette needing Escape twice to close.

## [0.4.0] - 2026-11-24

### Breaking
- Project renamed from cc-artex to ARTEX-CC. The binary is now `artex-cc` (was `cc-artex`) and the Go module is `github.com/SREsAreHumanToo/ARTEX-CC`. MCP tool names (`mcp__artex__*`) and `ARTEX_*` environment variables are unchanged.
- Relicensed from MIT to AGPL-3.0-only. Parts of ARTEX-CC are derived from AGPL-3.0 [ARTEX](https://github.com/BaaRai/ARTEX); see NOTICE. Releases v0.1.0 through v0.3.0 carried an MIT license file in error and are AGPL-3.0 as well.

### Added
- Web UI (`serve --web`, enabled in the Docker image): chat with a Claude subprocess runner, agents and presets, engagement tasks, live logs, commands log, intercept approvals, MCP server config, tool catalog, skills, token usage, workspace browser, LLM settings, and password auth.
- Exec-based plugin system for registering external tools.
- Multi-client MCP session tracking and the `list_sessions` tool.
- `traffic_patterns` tool for temporal traffic analysis and `traffic_clear` to delete captured traffic by host.
- Request size statistics in `traffic_stats`.
- `list_activity` `--since` filter and CSV export.
- `artex-cc init --dry-run` and `--format json`.
- `ARTEX_LISTEN` environment variable for the listen address.
- SQLite traffic DB health check.
- Docker image builds the web frontend and installs the Claude CLI.
- ARTEX-CC logo, favicon and brand mark; web UI links to its source code (AGPL section 13).

### Fixed
- `report_finding` and scanner ingest now create a graph node for each finding, so findings show up in `graph_overview`, the dashboard and the graph, and can be passed to `prove_goal`. `report_finding` returns the `node_id` to use.
- Dismissed findings and merged duplicates no longer count in the graph overview.
- `traffic_search` and `traffic_har_export` only ever returned empty-body responses.
- `traffic_stats` failed whenever average sizes were not whole numbers.
- `bind_finding_traffic` accepted snapshot ids that were never captured; it now validates them and is registered only with `--proxy`.
- Docker docs: HTTP MCP endpoint is `/mcp` with a bearer token (not `/sse`), the binary path is `/app/artex-cc`, and the stdio example no longer collides with the main proxy port.
- SSE connections flush on connect so the web UI's `EventSource.onopen` fires.
- Goreleaser v2 deprecation warnings.
- Windows builds failed because the web chat runner used Unix-only process-group calls.

## [0.3.0] - 2026-11-22

### Added
- `artex health --format json` for structured health check output (#105)
- `artex health --timeout` for configurable health check timeout (#108)
- Shell completions for `--format` and `--timeout` health flags in bash/zsh/fish (#106)
- Web UI: search page, coverage filter, traffic explorer with URL params
- Web UI: finding detail, asset chart, interactive legend, activity indicator
- Web UI: credentials export, activity export, report executive summary
- Web UI: 404 page, loading skeletons, settings stats and progress
- Web UI: timeline chart, severity bar, traffic export, empty states
- Web UI: connection banner, recent findings, syntax highlighting
- Web UI: graph tooltips, palette view-all, dashboard banner
- API handler tests (0% to 74% coverage)
- Tools test coverage pushed from 57.6% to 82.5% with evidence, ingest, traffic, export, and report tests
- Go Report Card, Go Reference, and License badges in README
- Traffic rewrite rule validation tests (`rule_test.go`)
- Good-first-issue templates (#105-#109)
- GitHub repository topics and metadata

### Changed
- Migrated `log.Printf` to structured `slog` in traffic/ and egress/
- 910+ test runs across all packages (up from 480+)

### Fixed
- `gofmt -s` struct alignment in health.go
- Goreleaser web build hook (`bash -c` wrapper)
- Missing `Link` import in Settings.tsx
- Homebrew tap upload permission (skipped until PAT configured)
- Ingest test data corrections

## [0.2.0] - 2026-11-21

### Added
- `artex health` subcommand for PostgreSQL connectivity checks
- `artex completion bash/zsh/fish` for shell completions
- `artex version --json` for structured version output
- `artex serve --timeout` for configurable graceful shutdown deadline
- Codecov coverage reporting in CI
- `gofmt -s` check in CI pipeline
- Tool reference documentation (docs/TOOLS.md)
- MCP client configuration guide (docs/MCP_CLIENTS.md)
- CHANGELOG.md
- AGENTS.md contributor guide
- CODE_OF_CONDUCT.md

### Improved
- Error message when ARTEX_PG is not set now shows both options with examples
- CONTRIBUTING.md with dev setup, testing, code style sections
- Roadmap refreshed with current stats
- Test coverage: report 96.1%, egress 98.9%

## [0.1.1] - 2026-11-21

### Added
- .deb package support via goreleaser nfpms
- Demo GIF in README
- Social preview image for GitHub SEO
- Homebrew tap shared with dfinstall at SREsAreHumanToo/homebrew-tap

## [0.1.0] - 2026-11-21

### Added
- 59 MCP tools across 10 categories
- PostgreSQL-backed exploration graph (goals, intents, facts, findings, hints, constraints)
- Asset management with bulk insert, DSL-based queries, and 6 asset types
- Finding triage: merge duplicates, dismiss false positives, duplicate detection
- Credential storage with AES-256-GCM encryption at rest
- Evidence capture (save, list, get, capture_command_output)
- Coverage ledger with gap analysis
- Report generation (markdown and CSV export)
- Passive reconnaissance (enrich_domain, enrich_ip, enrich_service)
- Scanner ingestion (nmap, nuclei, httpx, ffuf, masscan)
- Scope enforcement with override mechanism
- Multi-engagement switching
- Activity logging and audit trail
- Full MITM traffic recording proxy with SQLite index, HAR export, request replay
- Traffic rewrite engine with custom hook VM
- Egress governor with rate limiting profiles
- SOCKS5 proxy with UDP relay
- Raw TCP/UDP capture
- Transparent proxy (Linux)
- Intercept rules with allow/deny/ask actions
- Web UI with dashboard, graph visualization, findings, assets, and traffic views
- Self-hosted evaluation harness (Docker-based with DVWA, Juice Shop)
- Engagement export/import to portable JSON archives
- Cross-platform binaries via goreleaser
- Dockerfile for container deployments
- GitHub Actions CI with PostgreSQL service container

[Unreleased]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.9.0...HEAD
[0.9.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.8.1...v0.9.0
[0.8.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.7.2...v0.8.0
[0.7.2]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.7.1...v0.7.2
[0.7.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.5.1...v0.6.0
[0.5.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/SREsAreHumanToo/ARTEX-CC/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/SREsAreHumanToo/ARTEX-CC/releases/tag/v0.1.0
