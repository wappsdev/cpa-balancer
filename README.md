# cpa-balancer

A native plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) v8 that balances
several Claude accounts by their quota.

Every few minutes it plans which project works on which account, so that every account's week is
spent before it resets: quota that is about to be lost is used before quota that would carry over
(see "The plan"). Accounts can hold back a reserve,
and the Fable bucket is decided separately from the main one. The plugin:

- reads each account's usage from the rate-limit headers of every response (no extra requests);
- probes an account whose readings are stale or which CPA holds back, through Anthropic's usage
  endpoint (no model request, no quota spent), and releases it when its window has reopened;
- starts an idle account's 5-hour window with a one-token request, so a switch lands on a window
  that resets sooner;
- weighs accounts by plan (Pro, Max, Ultra) so their percentages add up;
- looks ahead at all accounts together: at the pace the work has gone, does the room last until
  the coming resets refill it, and if not, when does it run out and for how long;
- keeps 90 days of history and serves a page in CPA's Management Center.

## Requirements

- CLIProxyAPI v8 with native plugins enabled.
- Go 1.26 or later to build. The plugin is a `c-shared` library; the Makefile installs it for
  macOS on Apple silicon (`darwin/arm64`). Other platforms need their own CPA plugin directory.

## Build and install

    make test       # go vet + go test
    make install    # builds dist/cpa-balancer.dylib and copies it to ~/.cli-proxy-api/plugins/darwin/arm64/
    brew services restart cliproxyapi

CPA loads the library at startup, so restart it after every install.

## Configure

The config lives in CPA's config file under `plugins.configs.cpa-balancer`:

    plugins:
      configs:
        cpa-balancer:
          enabled: true
          mode: apply            # shadow: decide and record, but let CPA pick
          paused: false          # true: every pick goes to CPA's fill-first; no probes or anchors
          state_path: ~/.cli-proxy-api/cpa-balancer/state.json
          accounts:
            - auth_file: claude-xxxxxxxx-first@example.com.json
              reserve: false
            - auth_file: claude-xxxxxxxx-second@example.com.json
              reserve: true
          buckets:
            main: [claude-opus-5-5, claude-sonnet-5-5]
            fable: [claude-fable-5-1]
          thresholds:
            reserve_cap_far: 85    # reserve accounts, reset 48 h or more away
            reserve_cap_near: 90   # reserve accounts, reset 12–48 h away
            final_cap: 99          # every account
            session_cap: 98        # 5-hour window
            min_dwell_minutes: 60
            stale_hours: 6
            fable_warn: 80         # warn at this Mythos/Fable weekly share
          anchor:
            enabled: true
            model: claude-haiku-4-5-20251001
            fallback_model: claude-sonnet-5-5
          affinity:
            projects_dir: ~/.claude/projects   # Claude Code's projects directory
            folder_pins: {my-folder: claude-xxxxxxxx-first@example.com.json}   # optional
            session_pins: {<main session id>: claude-xxxxxxxx-second@example.com.json}   # optional
            move_idle_after: 60m   # a session idle for longer is placed again at its next request; "0" turns it off
            hold_pins: 0           # e.g. 20m: a pinned project's work waits up to this long for its account at a limit (see below)
          fill:
            enabled: true        # false: a new project goes to the account with the most room, as before
            min_room: 10         # percent of the weekly window under the cap; less is not a fill target

**Holding pinned work (`affinity.hold_pins`).** By default a pin holds until its account cannot take a
request, then the request falls back to another account (`folder_pin_fallback`). With `hold_pins: 20m`
a request whose pinned account is at a limit (a weekly or 5-hour cap, or a CPA cooldown) is refused
instead (code `pinned_account_held`; CPA answers HTTP 500 with the reason and the time the hold ends),
for up to 20 minutes after the balancer first saw that limit. After that the project's requests fall
back as usual, so work already in flight finishes on another account instead of waiting for a distant
reset. When the account reopens, the pin takes the work again, and its next limit starts a new hold.
The start of a hold is kept in memory: a restart of CPA starts it again. Missing or stale quota data,
and an account CPA does not list, never hold: a failing usage probe cannot stop the work. Pin the
folder of any session that must keep running through such a wait (an orchestrator with timers) to
another account. `0` (the default) turns the hold off.

The hold can also be set on the plugin's page, in the box above the sessions table: off, 10m, 20m,
30m or 60m. A value set on the page is kept in the plugin's state and **overrides the config's
`hold_pins`**, off included; the choice "use the config" removes it, and the config's value applies
again. This differs from pins, where a pin in the config wins and the page refuses to change it: a
hold is one setting, not one entry per key, so the most recent deliberate change wins, and a config
that sets `hold_pins` would otherwise leave the page control with no effect. The page shows the value
in force and whether it comes from the page or the config (`affinity.hold` in `/status`). The
page's value takes effect at once and survives a restart and a config change. Scripts can set it
with `POST /hold` and a body such as `{"hold": "20m"}` (`"0"` for off, `""` for the config's value);
a value that is not a duration is refused with HTTP 400.

An invalid config is not applied: the plugin keeps the previous one and reports
`config_error` on its page.

## Extra models

A Claude Mythos model that CPA's catalog does not have can be served through chosen accounts only
(for example a model that only one account is approved for):

          extra_models:
            - id: claude-mythos-5-2
              display_name: Claude Mythos 5.2
              accounts: [claude-xxxxxxxx-second@example.com.json]   # tried in this order
              context_length: 1000000
              max_completion_tokens: 128000
              thinking_levels: [low, medium, high, xhigh, max]       # adaptive thinking; omit for none

- The plugin registers the model with CPA for the `claude` provider (CPA's model registrar), so the
  built-in claude executor serves it. A plugin cannot read CPA's model registry, so the context,
  output limit and thinking levels are set here.
- CPA then offers every claude account for the model. The balancer's scheduler sends a request
  only to one of the model's accounts that CPA offers, and refuses it (`extra_model_unavailable`)
  when none of them can take it. It never falls back to another account. The pin holds while
  paused, in shadow mode, and over CPA's own pin (kept when it names one of the model's accounts).
  A session pin or a folder pin never moves a request to an account outside the model's set; one
  that names an account of the set is a preference, described below.
- Among the model's accounts the choice follows the normal path's rules, in tiers. First the
  usable ones: under their caps, their reserve included, with a fresh reading, not held back by
  CPA. If there is none, the ones held back by their reserve only: under `final_cap`, with the
  5-hour window under its cap. A reserve is spent here because refusing would end the session.
  Last, the ones with no fresh reading (a pause stops the probes) that CPA does not hold back.
  Within a tier the weekly reset that comes first goes first, then the order in `accounts`. An
  account at `final_cap` or its 5-hour cap, or one CPA holds back, is never chosen; with none
  left the request is refused. The order does not depend on `fill.enabled`.
- Before the tiers, the pin of the request's session is tried. It is found as on the normal path:
  the session's own pin, else its project's folder pin (`affinity.folder_pins` or a pin set on the
  page; a worktree's project is its main repository, unless the worktree has a pin of its own, and
  a session with no transcript takes its project from the `X-Wapps-Project-Root` header). The
  session pin outranks the folder pin, and the first one found decides alone: a session pin that
  cannot be used is not replaced by the folder pin. If that pin names an account of the model's
  set, CPA offers it, and it is in the first tier (usable now), the request goes there, even when
  another account resets first. Otherwise (the account is not in the set, is at a cap, is held
  back by its reserve or by CPA, or has no fresh reading) the pin changes nothing and the tiers
  decide as above. The pin is not used while paused or in shadow mode, as on the normal path.
  It applies the same way to a request pinned by `advisor_pin`, within the advisor model's accounts.
- A main session stays on the account it started on (its prompt cache is there) until that
  account is full. A request that account cannot take for a passing reason (a 5-hour cap, a
  cooldown) goes to the next account; the session then returns. Two things move a running session,
  as on the normal path: a usable pin that names another account of the set (the pin outranks
  where the session started; the move costs one prompt-cache rebuild), and `affinity.move_idle_after`
  (a session idle for longer is placed again as if it started).
- The scheduler matches the model name the way CPA routes it: spaces around it, letter case, a
  thinking suffix such as `(high)`, an auth prefix and a `[1m]` marker do not escape the pin, in
  any order.
- An id must start with `claude-mythos-` (lower case). Every request for an extra model is pinned,
  so an id that is also a catalog model would pin all of that model's traffic. The plugin cannot
  read CPA's catalog, and CPA updates the catalog from the network, so the family name is the rule.
- Each account must be one of `accounts`.
- An extra model may also be listed in `buckets.fable`, the bucket whose quota it spends. The bucket
  says which quota the model uses; `extra_models` says which accounts may serve it, and these are
  still the only accounts a request for it can reach. The balancer never spreads such a request
  over the accounts of the bucket. Listing it changes two things: a pinned account whose Fable
  share is at its cap is skipped (the tiers read the Fable bucket's limits, with the all-models
  week and the 5-hour window, not only the all-models week), and the model is counted once in the
  Fable/Mythos share and the usage meter, not twice. Do not list it in `buckets.main`: a Mythos
  model spends the Fable/Mythos share, so the config is refused with a message that names
  `buckets.fable`. Without a listing the tiers use the all-models week.
- CPA asks for the models when it loads the plugin and after a config change. The model stays in
  `/v1/models` while the plugin is loaded, even while none of its accounts is ready; a request
  then gets the refusal. The page lists each extra model with the state of its accounts.
- After an upstream error CPA cools the account down; requests for the model are refused until
  the cooldown ends.
- Mythos and Fable draw on one weekly share on the plans that have it. Every extra model is a
  Mythos model, so its requests count like a Fable bucket model's: the response's unified 7-day
  header updates the account's all-models week, its model lines are marked `Fable limit`, and the
  usage endpoint's Fable reading (the share itself) is kept fresh by the probes, even without a
  Fable bucket. No config is needed for this. The pin is unchanged.

### Mythos/Fable share warning

          thresholds:
            fable_warn: 80   # percent of the Mythos/Fable weekly share; the default

When an account's Fable reading from the usage endpoint reaches `fable_warn`, the Overview shows
one line for it: "Mythos/Fable share on <account> at 82% — consider switching the advisor to a
non-Fable model until the reset". `/status` carries it as `fable_warnings` (`auth_file`, `name`,
`util`, `resets_at`, `message`). It only informs and changes no routing. The reading counts what
Anthropic counts, so an advisor's iterations are inside it. It is only as fresh as the last probe
(`stale_hours`); an estimate after a reset never warns.

**Limits: in these cases the pin does not hold and a request can reach any claude account.**
The plugin cannot see any of them, so neither the config check nor the page can warn about them.

- **Never alias an extra model.** An `oauth-model-alias` entry, global or on one auth, whose
  upstream name is an extra model lets a request for the alias name pass the scheduler unmatched.
  A plugin's model registrar gets no view of CPA's alias table.
- **CPA's Home mode.** With Home mode on, CPA picks accounts without the plugin scheduler.
- **An interceptor call that fails.** When CPA's host gets an error calling the plugin's request
  interceptor, it logs a warning and the request goes on without a verdict. The advisor beta in
  its headers then pins it, whatever model its advisor uses, but an advisor that is only in the
  body passes the pin. The scheduler cannot tell such a request apart: the plugin's own model
  calls (the anchors) skip its interceptor by design, and refusing every request the interceptor
  did not see would refuse all traffic while the interceptor fails. A body the interceptor itself
  cannot read is marked.
- **A fused plugin.** When CPA recovers a panic inside its plugin adapter it stops calling the
  plugin's scheduler (it "fuses" it), but the extra models stay registered until the next config
  change or restart. Restart CPA, or remove `extra_models`, after a fuse is logged.

### Advisor pin

Claude Code sends a configured advisor as a server-side tool inside the main request: the body
names the main model (for example `claude-opus-5-5`) and the tool names the advisor's model
(`{"type": "advisor_20260301", "name": "advisor", "model": "claude-mythos-5-2"}`). The advisor
runs on the account that serves the request. The scheduler never sees the body, only the
`anthropic-beta` header that turns the tool on (`advisor-tool-2026-03-01`), and that header does
not say which model the advisor uses. When the advisor's model may only be used through certain
accounts, pin the requests whose advisor uses it to the accounts of its extra model:

          advisor_pin:
            model: claude-mythos-5-2      # an id from extra_models; its accounts serve the request
            beta_prefix: advisor-tool-    # optional; this is the default

- **Only the pinned advisor model pins.** The plugin's request interceptor reads the body before
  the pick and gives the scheduler its verdict in the header `X-Cpa-Balancer-Advisor`:
  - pinned when an advisor tool's `model` is the pin's model, compared as the scheduler
    compares an extra model's name (see "Extra models"), or when the interceptor cannot read
    the advisor's model (see below);
  - not pinned when the request's headers would pin it otherwise (the advisor beta) and the body
    has no advisor of the pinned model: an advisor of another model (`/advisor` set to Fable, say),
    or none at all;
  - nothing for any other request.

  A request with the verdict not pinned is placed as any other: affinity, folder and session pins, fill, move after
  idle. CPA's plugin host replaces a header of the same name with the interceptor's, so a client
  cannot choose the verdict. The two verdict values carry a random part that each CPA process draws
  for itself, and any other value of the header is no verdict: a client's own value does not unpin a
  request even when the interceptor did not run. Without a verdict the scheduler pins a
  request when any comma-separated value of any `anthropic-beta` header starts with `beta_prefix`,
  in any letter case and with spaces around it. The beta alone (in the header or in the body's
  `betas`) selects no advisor model, so it does not pin a request the interceptor has read.
- **Where the interceptor looks.** CPA decides on the body after translating it to Claude's format,
  and a translator can move a tool from elsewhere (the Responses API's
  `input[].additional_tools`), so the interceptor scans the whole body in the client's format,
  with gjson as CPA reads it: any object at any depth whose `type`, trimmed and in lower case,
  starts with `advisor_`. Such an object is an advisor tool when its type is `advisor_` and
  digits (a version), and its `model` is read. The blocks an advisor's earlier calls leave in the
  turns (`advisor_tool_result`, `advisor_result`, `advisor_redacted_result`,
  `advisor_tool_result_error`) carry no model and are skipped: the tool in the request decides,
  and Anthropic accepts earlier results after the advisor model is switched. They are skipped only
  outside every value named `tools`: CPA takes any `advisor_` type in its tool list as the advisor
  tool, a result type too, and its translators build that list only from arrays named `tools`
  (the top level, `input[].additional_tools[].tools`, a namespace tool's `tools`, `tool_choice`'s
  `tools`). Under a `tools` key a result type is pinned, like any other `advisor_` type that is
  not a version.
- **Fail closed.** The interceptor pins a body whose advisor model it cannot read: invalid JSON,
  nesting deeper than 64 levels, `type` twice or under an escaped name in any object, `tools`
  twice at the top or a top-level `tools` of another type, an advisor tool whose `model` is
  missing, not a string, twice or under an escaped name, and any other `advisor_` object. A body
  with two advisor tools is pinned when either one is. CPA's plugin host cannot remove a header
  after the pick (it drops an after-auth interceptor's `ClearHeaders`), so the marker stays in
  the request; CPA's claude executor forwards only its own list of client headers, and the marker
  is not on it.
- A pinned request goes to one of the extra model's accounts, chosen by the same pin preference,
  tiers, reset order and session stickiness as the model itself, or is refused (`extra_model_unavailable`),
  and never falls back: the advisor runs on the account that serves the request, so another
  account cannot run it. When none of the pinned accounts can take a request by the balancer's own
  readings, the interceptor ends it before the pick with HTTP 429 and an Anthropic error body
  (`rate_limit_error`) that says what to do: "All accounts approved for the `<model>` advisor are
  unavailable until `<time>`; switch the advisor to another model (/advisor) to keep working".
  The time is the earliest one at which one of the accounts can take the request again by the
  balancer's readings (its 5-hour window under its cap, its week under the final cap, the reserve
  spent), in the machine's local time; it is left out when no account has a known time (CPA holds
  each one back, or has no fresh reading of it). 429, because the usual cause is every account at
  its limit until a reset. The scheduler would refuse the same request (its readings are the
  same), so nothing is lost by ending it early. A refusal the scheduler makes itself (CPA offers
  none of the accounts the readings allow) gets HTTP 500, with the same message: a scheduler
  cannot set the status. A request for an extra model is ended the same way.
- Until a configuration is accepted (for example the first one is invalid), a request with an
  advisor tool of any model, or with the advisor beta and no verdict, is refused rather than
  handed to CPA's order. A request with the beta and no advisor in the body gets the verdict not
  pinned and goes to CPA's order.
- The pin holds like an extra model's: over fill, the home, CPA's own pin, while paused and in
  shadow mode. Session and folder pins only choose among the advisor model's accounts, as for an
  extra model (see above). A pinned request is not a placement of its session, so the Sessions
  card shows no reason for it. A
  request for an extra model keeps that model's own accounts, with or without the beta.
- Without `advisor_pin` the header changes nothing, and the interceptor marks nothing.
- The page lists the pin with its accounts and their states (`reserve` when only the reserve holds
  an account back, `full` when the all-models week is at its cap). When no account can take a
  request (each one full or held back) it warns that the advisor model should be switched, or a
  reset awaited. The limits above (aliases, Home mode, a fused plugin) apply here too.

## Page

Management Center → **Account Balancer** (sign in with "Remember password"):


- header: balancing On / Paused, mode apply / shadow, Run now
- Overview: chosen account per bucket with the reason, accounts, projects now (the account each project is served by and its use of that account's weekly quota over the last 5 hours), sessions grouped by project (with pins and the Dengele rebalance), recent changes
- History: 24h · 7d · 30d · 90d of weekly and 5-hour utilization, active account and tokens
- Settings: accounts, thresholds, buckets and anchoring, saved through CPA after a review

State: `~/.cli-proxy-api/cpa-balancer/state.json`. History (90 days of 5-minute slots):
`~/.cli-proxy-api/cpa-balancer/history/`. Log lines go to CPA's log with the prefix
`cpa-balancer:`. A state file that cannot be read (broken, or larger than 16 MB) is renamed to
`state.json.bad-<time>` and the balancer starts empty; the log line says so. The pins, hold and
reset rights set on the page are in that copy.

## Sessions

Claude Code sends its session id with every request, and CPA hands it to the plugin. The balancer
counts each session's requests, failures and input, output and cache tokens per account and per
model, in the same 5-minute slots as the rest of the history, with a subagent's use also rolled up
into its parent. Requests without a session id are counted as `no session`.

The Overview shows them for the last 5 hours and the last 7 days (rolling windows, not an
account's own quota window), grouped by project folder (see "Project affinity"). When the page
opens, it shows one row per project, the largest first, all closed: requests and tokens (input,
output and cache writes) of the window in view with the other window beside them (`5 h` or `7 d`),
its share of the window in view and its account. A project is a repository: its totals and its
`~% Ultra` include its git worktrees. Open a project to see its own sessions and one sub-row per
worktree (named by its directory, the full path in the tooltip, with its own totals and its own pin
choice), a worktree to see its sessions, and a session to see its subagents; the open ones are
remembered in the browser. A session
row has its id (first 8 characters; the full id is in the tooltip), when it was last seen, requests,
tokens (cache reads and the accounts it used are in the tooltip) and its share of the window.
Sessions with no known folder (no transcript and no project root header, see "Project affinity"), and requests without a session id, are one group, `no project`. A
project's totals are summed from every session of the window, so they are complete even when the
week lists only its 30 largest sessions; what the list leaves out is one line under the project.
`/status` carries the same data as `sessions.five_hour` and `sessions.week`:
`total` and `accounts` are the window's own counts, each row has `own` (itself alone) and `total`
(with its subagents), and the listed root sessions' `total` plus `other.total` always equal the
window's `total`. The week lists its 30 largest roots; the 5 hours are not cut.

CPA names a Claude Code session `claude:<sid>` and a subagent `claude:<sid>:agent:<agentId>`. The
balancer stores the main session as `<sid>`, the name of its transcript file, and a subagent as
`<sid>/<agentId>` under its parent (nested subagents the same way), the same keys the transcript
store uses. An id in another form is kept as it came.

A session id comes from a client header, so only a plain id (up to 128 of `A-Za-z0-9._:-/`) is
stored as given. Anything else, and every session past 200 in one slot, is counted under
`(other)`. Subagents are listed at most 8 levels deep; anything deeper is folded into its ancestor at the
last level. Model names are checked the same way and each map in a slot keeps at most 8 keys, so a
client cannot grow the history without bound. Slots written before sessions were recorded count
as `no session`.

Advisor models' calls are not seen live: CPA reports only the top-level `usage` of a response,
which leaves the advisor iterations out. Claude Code's transcripts hold them; see the transcript
section. The percent below does not count them either. CPA's response and stream-chunk
interceptors could show the plugin the response body, but the plugin does not use them: a stream
interceptor would be called for every chunk of every response, and a panic there fuses the
plugin, scheduler included. Anthropic's own Fable reading includes the advisor's use, and the
Mythos/Fable share warning reads it.

### Use of an Ultra account's limit window (`~% Ultra`)

Every project, session and subagent row shows what it used of **one Ultra account's limit window**
(plan `max_20x`, which the page calls Ultra) in both windows, whichever one is in view, such as
`5h ~3.2% · 7d ~12.0%`; a row that is in only one window shows `—` for the other. A line under the
Sessions header says what the percent is based on, from the window length and the unit the status
serves. It is an estimate, and it is learned, not assumed.

- **Each Ultra account is its own meter.** An Ultra account reports one `main` limit with a
  `resets_at`, and no 5-hour limit. Its utilization opens each window at zero. The balancer
  reads that utilization from the history, finds each window where the utilization falls by 3
  points or more (a reading corrects itself by a point at most in the history), and divides what the meter shows by what the account served since its window
  opened. That is the account's factor (percent per one million units of use). A row's share is
  its use on each Ultra account times that account's factor. Nothing is averaged across
  accounts, and no constant is built in.
- **The rows add up to the meter.** For each Ultra account, every session, subagent and the
  requests without a session add up to the account's utilization in the current window, less
  what rose outside the proxy (below). Checked on the real history: 29.00 of 29.0 and 89.00 of
  89.0 points on the two Ultra accounts.
- **One unit of use** is input tokens + output tokens + cache writes + 1.5% of cache reads. The
  basis was chosen on the history of two Ultra accounts: the factors of their spans spread by
  15% (standard deviation over the mean) on input and output alone, by 8.7% with cache writes
  added, and by 5.5% with the cache-read fraction on top (the fraction was fitted; the spread
  is flat between 1% and 2%). Cache writes were recorded from 2026-11-01 on, so a window opened
  before that is not a valid sample.
- **Windows.** The window length is measured from the gaps between the resets seen in the
  history (the median), and shown in the tooltip; nothing assumes it. A window needs 5 points on
  the meter to give a factor, because the meter moves in whole points; below that, the previous
  window's factor is used, and when there is none, or the account's window was already running
  when the history began, the row shows `—`. A rolling 7-day figure crosses resets: each slot of
  use is priced with the factor of the window it fell in, so the part before a reset uses the
  previous window's factor. The history is read back 15 days for this, so the previous window
  is there.
- **Other plans stay apart.** An account on any other plan (for example Pro) learns nothing and
  is not in the percent. Its tokens are listed in the cell's tooltip (`On Pro: 1.2M tokens`).
- **Models.** Every model draws on the same meter, and the balancer does not weight models
  apart. Per-model weights are not learned yet: a per-model fit over the intervals between
  readings (opus and sonnet, whose mix varied from 1% to 72% of the use) did not beat a single
  factor on windows held out (an error of 0.62 points per interval against 0.61), and the two
  weights it found were close (0.26 and 0.23 points per million units). Nothing is built in
  between models. Fable use also counts toward the same meter, so it is inside the percent; its
  models are marked `Fable limit` on the model lines. Only one interval had Fable use, too
  little to fit it apart. The fit grouped the models by family, which is coarser than the
  folding of the model lines below.
- **Model lines.** A project or session row lists each model it used, by first seen, with first
  and last seen (to the 5-minute slot) its tokens (input, output, cache writes) and its share of the row, the
  subagents' use apart (`2.5k in subagents`), so a session whose subagents run another model has
  not switched. Variants of one model, a context size (`name[1m]`) or a date (`name-20251001`,
  `name@20251001`), fold into one line; the row's `models` keeps the names as stored, and the
  lines add up to the row's `total`. A name that is not plain stays under `(other)`.
- **Outside the proxy.** The meter counts all use of the account, including use that never went
  through the proxy, which the balancer cannot see. A rise of the meter between two readings one
  slot apart, with no use of the proxy in the hour either side, is counted as outside the proxy:
  it is taken off the meter before the factor is worked out, so it does not make the sessions
  look dearer, and it is shown apart in the header line (`outside the proxy: 6 points of
  <account>`), in no row. Readings with a gap between them are not counted (the balancer may
  not have been running). Use outside the proxy that happens next to proxy use cannot be told
  apart, and stays in the factor. On the history measured (two Ultra accounts, 44 days) one
  account had no such rise; the other had 23 of 683 points, one run of four hourly steps (8
  points) and single points besides, none since 2026-11-03.

`/status` carries `meter` (the plan label, the unit, the models of the Fable limit), for each
Ultra account `accounts[].meter` (`known`, `per_million`, `from_previous`, `window_hours`, `outside`) and
`plan_label`, and on every project (`affinity.projects[]`) and every session row (the
`sessions` rows and their `subagents`) `planShare5h` and `planShare7d` (percent of one account's
limit window, `null` when it cannot be priced, or, on a session, when it has no row in that window) and `elsewhere5h` and `elsewhere7d` (tokens on
accounts with no meter). Rows also carry `model_lines`; projects carry them as `models` in each of
their two windows.

### Projects now (`live_projects`)

The Overview card "Projects now" lists each project with use in the last 5 hours, the one that took
most first: the account its requests go to now, and what it used of each account in the last 5
hours as a **share of that account's weekly quota** (percentage points of the week, not of the
5-hour window), with a total. It refreshes with the status.

- A project is a repository: its git worktrees are rolled up into it and named under it.
- The **current account** is the account of the project's latest 5-minute slot with requests,
  read from the history, not from the affinity picks: requests of the advisor and extra-model path
  are recorded in the history but not in the picks. With several accounts in that slot, the one
  with most requests is current and the others are listed as `also`.
- `weighted_tokens` is the use on the meter's basis (`meter.basis`: input + output + cache writes +
  1.5% of cache reads), and `weekly_points` is that times the account's meter, `per_million` over a
  million. It is the same price the Sessions card uses (each slot at its own meter window's
  factor), so a project's points add up with the rest of the account's. `weekly_points` is `null`
  when the account's meter is not known; the total adds the known points and carries
  `partial: true` when some are not.
- Requests that came without a session or without a folder are not a project and are not listed.

`/status` carries `live_projects`, for example:

```json
{
  "project": "-Users-me-Projects-alpha",
  "worktrees": ["feature-a"],
  "current": "account-a@example.com.json",
  "current_at": "2026-12-05T10:20:00Z",
  "also": ["account-b@example.com.json"],
  "accounts": {
    "account-a@example.com.json": {"requests": 5, "weighted_tokens": 4030000, "weekly_points": 20.0},
    "account-b@example.com.json": {"requests": 2, "weighted_tokens": 3000000, "weekly_points": null}
  },
  "weekly_points": 20.0,
  "partial": true
}
```

Accounts are keyed by auth file, as everywhere in `/status`; `accounts[].name` is the display name.

## Project affinity

Every Claude Code session is bound to an account through its project folder, so all sessions of one
folder use one account (and one prompt cache). Each rule below applies to requests of the configured
buckets, in `apply` mode and not paused; `shadow` and paused hand every pick to CPA as before.

- **Session and folder.** CPA gives the scheduler plugin the client's request headers, not its own
  `claude:<sid>` ids (it makes those later). The balancer reads `X-Claude-Code-Session-Id` and
  `X-Claude-Code-Agent-Id`, and builds the same key the history uses (`<sid>`, or `<sid>/<agentId>` for a
  subagent). A session's folder is the directory under `affinity.projects_dir` that holds
  `<sid>.jsonl`; a subagent uses its parent's folder. When a resumed session has a file in two
  folders, the one written last is its folder. The balancer lists directory names and stats the file
  (its modification time). It never opens a transcript. The lookup is cached (a hit for 60 seconds,
  then looked up again; a miss for 5 seconds, because Claude Code writes the transcript after the
  first request). A session with no header, no folder yet or
  an id that is not a plain one has no project: its pick is CPA's, as before.
- **Project root header.** A client that cannot write transcripts under `affinity.projects_dir`, such
  as a local job runner, can name its project in `X-Wapps-Project-Root: <absolute path of the
  repository root>` on every request. The balancer writes the path as Claude Code names a folder
  (every character that is not an ASCII letter or digit becomes `-`; `/home/u/proj` is
  `-home-u-proj`) and uses that folder as the session's folder, but only while no transcript holds
  one: a transcript always wins, and takes over as soon as the index finds it. The header is read
  on every request of the Claude provider, in every mode, so the status groups the session even in
  `shadow` mode or while paused (nothing is placed then). It is ignored when the value is not an
  absolute path, is longer than 4096 bytes, has a control character or invalid UTF-8, is `/`, or
  gives a folder name that is not a valid project (more than 255 bytes). The path is cleaned first
  (`/a/b/` is `/a/b`). The folder then acts like a transcript's: it picks the project's home, a
  folder pin on it applies (so a job follows its project's pin), and a git worktree path joins its
  repository's project. A session with no transcript and no header stays in `no project`. The
  folder is remembered in memory (the 5,000 most recently seen sessions) and recorded with the
  session in the history, so the grouping lasts for the whole window and survives a restart; the
  balancer reads it back from the last 7 days of history at start. The header is supplied by the
  client, so a client can label its own session with any project. That changes the grouping of that
  session and its project's pin choice, nothing else.
- **Worktrees.** The git worktrees of one repository are one project. A folder name is a working
  directory with every character that is not a letter or a digit written as `-`, so it is ambiguous.
  The balancer finds the directory by walking the file system from `/` and matching the encoded names
  (bounded work, cached for 10 minutes; a re-check that finds nothing keeps the earlier answer). There
  it reads `.git` and nothing else: a directory means a main repository; a file `gitdir: <path>` that
  names `<common>/worktrees/<name>` means a linked worktree, and the main repository is the directory
  that holds the common git directory. The repository must name the folder back
  (`<gitdir>/gitdir` is the path of that `.git` file, and `<gitdir>/commondir`, when present, is
  `<common>`), so a folder cannot claim another repository's worktree; a worktree moved by hand
  joins again after `git worktree repair`. Only regular files are read, without blocking. It never
  runs git. A submodule, a folder it cannot find, and a subdirectory of a repository stay
  projects of their own. Homes, folder pins, balancing and a rebalance use the main repository's
  folder as the project, so a folder pin on it holds for its worktrees; a folder pin on a worktree's
  own folder holds for that worktree alone. Keys stay the folder names Claude Code made. A home stored
  under a worktree's folder before this existed is ignored.
- **The plan** (part of fill). Every 5 minutes each project without a folder pin is placed again for
  the work as it goes now, by fixed rules (`internal/plan`):
  - The account whose unused room is **lost first** is spent first. Room is lost at the weekly reset,
    or at the end of an unused reset right (below) when that comes sooner. A fresh week is started
    only when nothing that is lost sooner has room.
  - An account with a **5-hour limit** can only be spent slowly, so it runs beside the others when its
    time gets short: when all but 24 hours of the time it has left are needed to spend its room. It
    then gets projects for the pace it needs, not for more than its limit lets through (one project
    alone may be up to 1.6 times as fast: at the limit it works elsewhere for the rest of the window).
    It keeps them until it has 30 hours to spare, so that they do not go back and forth. What one
    full 5-hour window holds of the week is measured from the last 14 days of history (28% on an
    Ultra account in December 2026); until then it is taken as 20%.
  - A project's pace is what it used in the last 5 hours, priced by the accounts' own meters, in Pro
    plans' points. A project with next to no use is idle and waits on the account lost first.
  - Small changes of pace move nothing: a 5-hour account keeps its projects while they are between
    0.7 times what it needs and 1.1 times what it lets through.
  - A project that moves takes its running sessions along **at once** only when the account cannot
    wait (the same 24 hours); this costs each one a prompt-cache rebuild. Otherwise a session moves
    when it is idle (see below). Subagents move with their session.
  - An account in a 5-hour cap or a cooldown keeps its projects, and their requests take a detour to
    the account lost first whose limit can carry the work. (A session that starts meanwhile may place
    its project elsewhere, see Fill; the next plan brings it back when the account needs it.)
  - A small plan (Pro) gets a project only from the plan, once its pace is known to fit; a session
    does not start there while another account can take it.
  - `Dengele` shows and makes the same plan at once. Nothing is planned in shadow mode, while
    paused, or with fill off. No model is asked: the same readings always give the same plan.
- **Reset right.** Now and then an account has the right to reset its week by hand, to be used before
  some date. Enter that date on the account's card. Until then the use of the account comes back with
  the reset, so the account counts as lost at that date and is spent before it. When it is time (within
  3 points of the cap, or 2 hours before the right ends, and once more 30 minutes before) the alert
  channel says so; with under 10% used it does not. The balancer never uses the right itself. It
  removes the date when the right was used (the week's use falls by 10 points or more with no reset
  due) or has ended. `/status` has it as `accounts[].reset_right`; scripts set it with `POST /right`
  and `{"account": "<auth file>", "until": "2026-12-25T07:59:00Z"}`, `""` removes it.
- **Fill** (`fill.enabled`, on by default). Every account's week should be spent before it is lost. The
  plan above looks at all projects; between two plans, these rules place a session that starts.
  The order is: session pin, folder pin, fill, home. When a main session without a pin starts, its
  project keeps its home only while the home's account is usable and has not reset since the project
  was placed there. Otherwise fill places the project again: on the account CPA offers for the
  request whose room is lost first, among the usable ones (under their caps, their reserve
  allows it, not held back) with a real reading and at least `fill.min_room` of room under the cap.
  An account with no fresh reading is never usable, and an estimate the balancer makes after a
  reset (a fresh week at 0 %, until a real reading comes) does not count as a real reading.
  Accounts that reset within the same minute tie, and the balancing rule below decides between
  them; with no account above `fill.min_room` the balancing rule places the project. A running
  session is not moved by fill while its prompt cache lives, since that would cost the cache: it keeps
  the account it started on until that account is full, until the plan needs its project's account
  used now, or until it has been idle for longer than
  `affinity.move_idle_after` (`60m` by default). The prompt cache expires after idle time (Claude
  Code asks for at most a 1-hour cache), so a session that sent no request for that long is placed
  again at its next request, as if it were new: session pin, folder pin, fill, home, with the same
  rules. This keeps a session that runs for days from holding an account whose week resets later
  while the earlier-resetting account's week goes unused. `"0"` or an empty value turns the rule
  off; a negative or unreadable value is refused like any invalid config. A pinned session or
  folder is not affected, and a subagent never moves on its own: it follows its main session, and
  its requests count as the session's activity. A request the account cannot take now (5-hour cap,
  cooldown) takes a detour, as below. Where each running session started, and when it last sent a
  request, is kept in memory (500 sessions) and is handed to the new engine on a config change;
  after a CPA restart a session counts as new. The page says `fill: resets in Xh with Y% room` for a
  placement by fill, as it was at that moment, `running session: stays where it started` for a
  session whose project has moved on, and `idle 2h 10m, placed again: ` before the reason of a
  session the idle rule moved to another account (`idle_seconds` in `/status`). Extra models are
  not touched by fill. With fill off, the rules below are the whole story.
- **Stay until full.** With fill off, a project stays on its home account until that account reaches its weekly cap,
  the cap in force from `thresholds` and the account's reserve (the same cap the balancer switches on).
  Only a fresh weekly reading at or over the cap is "full". A 5-hour cap, a CPA cooldown, stale data
  or an account CPA does not offer for a request is a detour for that request: the project keeps its
  home and the request goes to another account (reason `fallback`). When the home is full the project
  moves to another account and stays there. A project never moves only to balance. With fill on, a
  5-hour cap or a cooldown is still only a detour for a running session, but a session that starts
  while the home is held back places the project again (see Fill).
- **Balanced start.** With fill off, a new project, and a project that moves, goes to the usable account that is
  furthest below its fair share (with fill on, this rule only breaks a tie between the first resets). An account's share of the room is its weekly headroom: room under
  the cap in percent, times the plan's size (a plan not read yet counts as one Pro), as a part of the
  usable accounts' total. Its share of the load is the weight of the projects homed there, plus the
  new one, as a part of the total. The score is the first minus the second, so equal accounts split
  three new projects 2 and 1, and a Max account takes more than a Pro one. A project's weight is half a unit
  for being a project plus up to as much again by its tokens of the last 7 days (input, output and
  cache writes, read from the history and refreshed every 5 minutes) relative to the average used
  project; one that has used nothing yet weighs 1. Tokens alone would make many small projects
  weigh nothing next to two big ones, and every one of them would stay where the room is. A folder-pinned project counts on its pin's account.
  A tie goes to CPA's existing order. If no account is usable the project keeps its home and CPA's
  existing order decides (it releases reserves and uses credits as before). A project that has room
  never moves only to balance; "Rebalance" below is the owner's action for that.
- **Rebalance.** The `Dengele` button on the Sessions card (rebalance now) places every project without a
  folder pin again by the same score. It shows the plan first (project, from, to) and changes nothing
  until Apply. Projects with a folder pin stay, and count as load on their account. The plan starts
  from nothing, with the heaviest project first, so it does not depend on where projects are now:
  applying it twice changes nothing the second time, and a project whose account ties keeps it. A
  project may stay on any account that is not full, but it moves only onto a usable one: an account
  in a detour (5-hour cap, CPA cooldown, disabled) keeps its projects and is never filled, since
  every request of a project placed there would be a fallback. An account with no fresh weekly
  reading counts as having no room. With no account to go to, the projects stay. The log says how
  many moved, never which. With fill on, the button makes the balancer's own plan instead (see "The
  plan" above), at once and not at its next 5 minutes; that one starts from where the projects are.
- **Pins.** A folder pin and a session pin (a main session's id; its subagents follow it) hold until the
  pinned account is full or held back. Then the request falls back like any other (with fill on, to
  the first reset with room, in fill's order), and the page says so; the pin returns when the
  account has room. A session pin outranks a folder pin, and either outranks
  the home. A home no request has used for two weeks is dropped (in apply mode), so a project
  root nobody uses does not stay as load; a project that returns later is placed as a new one.
  Pins come from the config (`affinity.folder_pins`, `affinity.session_pins`, read only on the
  page) and from the page (kept in the state file). Limits: 100 folder pins and 200 session pins in
  each place; the state keeps at most 200 project homes (the least recently used one is dropped).
- **Fable.** A project moves only when its all-models week is full. A full Fable week alone sends that
  Fable request to another account and leaves the project where it is.

The Sessions card shows a project's account and why (its `folder pin`, else its `project home`, and
whether that account is full), and a session's account and why: `project home`, `folder pin`,
`session pin`, `fallback after cap`, `folder pin: account full, fallback`, `session pin: account
full, fallback` or `no project`; with fill on also `fill: resets in Xh with Y% room`, `running
session: stays where it started`, and `idle 2h 10m, placed again: ...` for a session the idle rule moved. Each project row and each main-session row has an account choice:
`no pin` or one account. Choosing an account sets the folder pin or the session pin (the `/pin`
route) at once, and `no pin` clears it, so the choice always shows which pin is active. A pin set in
the config is shown and cannot be changed there. A pin on a folder or a session the window does not
show is listed under the table ("Pins outside this window"), with "Unpin". A folder name is user
data, so the page escapes it and the plugin keeps it out of its log and its recent changes. The history
holds a folder name only for a session the project root header placed (see above). The picks behind the card are kept in memory (500 sessions); homes and pins are in the
state file, which is written at once when a pin or a rebalance changes it. The page finds a session's
folder through `affinity.session_projects` and a project's use through `affinity.projects` in
`/status`, both read from the history and the folder names, so they survive a restart.

## Unused at reset

The waste meter measures what fill is for. At each reset of an account's all-models week, the
balancer records the room it still had: 100 minus the window's last reading, times the plan's size
in Pro plans (an unknown plan counts as one), in "wasted points". The last reading is the one taken
before the reset; its time is kept with the record. A reset that passed while CPA was down is
recorded at the next start, from the reading in the state file; each reset is recorded once. A
week with no real reading at all (the account was idle, and nothing read it) counts as all wasted:
100 times the plan's size, marked "estimated". The
state file keeps the last 12 resets per account. The "Unused at reset" card lists each account's
last resets and its totals of the last 7 and 30 days, and `/status` carries them as `waste` on each
account. It is read only and changes no placement.

## Transcript history

Claude Code writes every session to a transcript file, with the exact token counts of each
message. The balancer reads them into a store of its own, apart from the live history. The two
never mix: a transcript names no account and sees none of the proxy's quota readings, so its
numbers are not added to an account's figures, to the live sessions or to the charts, and nothing in
them is estimated.

`cpa-balancer-import` (`make build-import`, then `dist/cpa-balancer-import`) writes the store. It
reads only the usage fields of assistant messages, never their text, and prints counts and dates
only:

```
cpa-balancer-import --projects <transcripts dir> --state <balancer data dir> --dry-run
cpa-balancer-import --projects <transcripts dir> --state <balancer data dir>
```

The store is `<state>/transcripts/<YYYY-MM-DD>.jsonl` (UTC days), next to `history/`. Claude Code
deletes old transcripts (after about 30 days), so a run does not rebuild the store from scratch: it
replaces the day files of the last 28 days that it found messages for (Claude Code deletes a
transcript by its age, after about 30 days, so those days are complete). A day older than 28 days
is written only when it has no file yet and is never replaced, so a day whose transcripts are
partly deleted is not shrunk. The store therefore keeps history after the transcripts are gone, up
to 90 days, when a day file is removed. Running it again on the same transcripts leaves the same
bytes. A run that finds no message at all (a wrong or empty `--projects`, with `--dry-run` too)
fails with a non-zero exit code and writes nothing. Each file is replaced atomically, but the
store as a whole is not: a crash in the middle leaves every day file self-consistent, some of them
possibly stale, and the next run puts it right. Error messages never name a path. The importer
never opens `history/`. Each line is one session, UTC hour and model with `requests`, `input_tokens`,
`output_tokens`, `cache_read_tokens` and `cache_creation_tokens`:

- A message that spans several lines counts once, and a message id counts once whichever
  transcript holds it (a resumed session copies earlier messages); a message with no id counts
  once per transcript line.
- A main transcript is the session `<uuid>`, its file name. A subagent transcript
  (`<uuid>/subagents/**/agent-<id>.jsonl`, workflow agents included) is kept under `<uuid>/<id>`,
  the form the live path uses (see above), and a transcript whose name holds no agent id counts
  under the session. A row is never counted twice: a session's figure with its subagents is the sum of
  its own row and its children's, which the plugin works out when it reads.
- An advisor model's iteration (`usage.iterations`, type `advisor_message`) is its own row, with
  the advisor model and `"advisor": true`. The top-level usage leaves it out, and so do the session
  totals and the window's `total`; `advisor` carries it.
- A session's name is stored once, in `titles.jsonl`: the name set with `/rename`
  (`custom-title` line), else the agent's name (`agent-name`), else the one Claude Code makes up
  (`ai-title`), with its kind. Each kind can repeat in a transcript and the last one wins. Names
  are merged across runs: a name from this run replaces the session's old one, and a session this
  run did not see keeps its name for as long as it has rows in the store. Sessions whose id is
  not a plain one are all stored as `(other)` and get no name. Only the
  session's own main transcript names it: a line that says it belongs to another session, and a
  subagent's file, are not read for names. Control and format characters are removed and a name is
  cut at 120 characters. These three line types are read for that one field each, never any
  message text. A name is user text and is escaped on the page like every other value.
- Ids and model names have the same bounds as the live store: a name that is not plain (letters,
  digits and `._:-/`, up to 128 for a session, `[]@` and 64 for a model) is stored as `(other)`;
  a line past 4 MB is skipped.

The Management Center shows it on the History tab as "Transcript history", with a 7-day and a
30-day switch: the largest sessions (30 listed, the rest summed), each with its tokens by model
and the advisor models' tokens apart, its 10 largest subagents nested (the others on one line). A named session shows its name with the
short id beside it. It is labelled "From Claude Code
transcripts — not proxy quota; no account". It is served by `GET /transcripts?range=7d|30d` (below).
The plugin only reads the store, and only the day files of the range, at most 200,000 rows a
request (`truncated` says so when more were there).

## Look-ahead

The weekly look-ahead runs the use through the accounts at the work pace, in Pro-plan points an
hour, idle time included. The balancer measures it four ways, each built to catch a different way
the use goes (`pace.methods` lists the ones present, `pace.absent` the others with a short
`reason`, `pace.basis` names the pick). The pace is `typical`'s, a heavy but normal day. When
`typical` cannot be measured, it is the fastest of the other three (the worst case; a tie goes to
`now`, then `trend`, then `peak`):

- `peak`: spiky days. The heaviest 24 h ending in the last 7 days, as if it came every day
  (needs 2 h of work in those 24 h).
- `typical`: a heavy but normal day. The 75th percentile of the last 7 days' working days: the 7
  non-overlapping 24 h windows ending now, a day ago and so on, each kept when it has 2 h of work,
  at its pace, by linear interpolation between the closest ranks (needs 2 such days).
- `trend`: where the use is heading. The last day's pace plus half of the change from the last 3 days'
  pace (lower when use slows down, never below 0; needs 2 h of work in the last 24 h).
- `now`: the session in progress. The last 5 h's pace while working, at the hours a day worked over
  the 7 days (needs 30 min of work in the 5 h).

With no method present the pace is the 7 days' (basis `7d`, needs 2 h of work); with less, each
open window's own average (`source: average`).

Each account in `week.accounts` has its next event at that pace: `handoff` (when the balancer
leaves it at its cap) and `exhausts` (the room runs out on it). `capped` is the first moment in
the whole look ahead (two windows), in any window, at which the account reaches its cap at that
pace; where `handoff` is set it is the same moment, and it is absent when the account never caps in
the look ahead. `margin` is the smallest of 1, 1.2
and 1.4 times the pace at which the account reaches its cap within its current window (absent: not
even at 1.4). `lasts` is the same scale for all accounts together: the largest multiple of the pace
at which the room lasts.

`week.by_method` runs the same week at each method's pace, always `peak`, `typical`, `trend` and
`now` in that order: its `per_hour`, `verdict`, `lasts`, `runs_out`, `dry` and `accounts`, with the same meaning
as the fields above. The method the pace comes from is marked `used: true`, and its entry is the
same as those fields. A method not present has only its `name` and `reason` (`less than 30 min of
work in the last 5 h`). With no measured pace (each window's average) `by_method` is absent. The
page shows them in a table under the outlook, a method not present as `—` with its reason.

## Why CPA holds an account back, and login alerts

CPA's `unavailable` flag covers a refused login, a cooldown and a quota error alike. The page and the
`eligibility` text in `/status` say which one it is, from CPA's own auth-file fields (`status_message`,
`next_retry_after`, `disabled`). `unavailable_reason` in each account of `/status` holds the same text.

| CPA says | The page shows |
|---|---|
| `disabled: true` | `disabled in CPA` (only this one is called disabled) |
| status message with `invalid grant`, `invalid_grant`, `refresh token invalid` or `refresh token expired` | `needs a new login (refresh token refused)` |
| status message `unauthorized`, alone or with a reason in brackets | `needs a new login (rejected as unauthorized)` |
| status message `token expired` | `token expired and CPA could not refresh it` |
| `next_retry_after` in the future | `cooldown until 15:30 (quota exhausted)`; the date is added when it is not today |
| anything else | `unavailable in CPA`, with CPA's message in brackets |

When a login fails (the first two rows), the balancer tells you once, naming the account and the
fix (log in again). It does not repeat at each poll. The mark is kept in the state file, so a CPA
restart does not repeat it either. When the login works again the mark is cleared, so a later
failure alerts again. A send that fails is tried again at the next poll. A cooldown never alerts.

The alert goes to a Discord webhook. The URL is read once when the plugin loads, first from CPA's
environment, then from a private file. The URL is a secret: the balancer never logs it and the
repository holds none.

| Source | Meaning |
|---|---|
| `CPA_BALANCER_DISCORD_WEBHOOK_URL` | A Discord webhook URL in CPA's environment (wins when set). |
| `~/.cli-proxy-api/cpa-balancer/discord-webhook` | The same URL on the first line of a file. It must be a regular file (not a symlink) of the user running CPA, at most 4 KiB, with mode 0600; anything else is refused with a log line that names the problem. |

Either must be an `https` URL on `discord.com`, `discordapp.com`, `ptb.discord.com` or
`canary.discord.com`; any other is refused with a log line and alerts are off. The log names
accounts as the page does, not by their auth files.

Prefer the file. CPA is started by `brew services` (a launchd job), which does not read your
shell profile, and Homebrew regenerates the job's property list when the service is
re-registered, so an `EnvironmentVariables` entry there can disappear. The file sits next to the
balancer's state and survives restarts and upgrades. Write it without echoing the URL, for example
`umask 077; printf %s "$URL" > ~/.cli-proxy-api/cpa-balancer/discord-webhook`, then
`brew services restart cliproxyapi`. Without either source, alerts are off and the balancer logs
that once.

## Roll back

Pause it on the page (or set `paused: true`) to hand every pick back to CPA's fill-first
order. To unload it entirely, disable the plugin in the Management Center's plugin list or set
`plugins.configs.cpa-balancer.enabled: false` and restart CPA.

## Management API

Under CPA's management API, at `/v0/management/plugins/cpa-balancer`, with CPA's management key:

`/status` and `/outlook` are built once for all callers and kept for 5 seconds; an older view is answered at once while one rebuild runs, and none older than 60 seconds is answered. A pin, `/run`, `/recheck`, an applied `/rebalance` and a configuration change drop the kept view, so the next answer shows them.

| Method | Path | |
|---|---|---|
| GET | `/status` | accounts, readings, caps, the decision per bucket, recent changes, the sessions of the last 5 hours and 7 days, `live_projects` (each project with use in the last 5 hours: its current account and its weekly points per account, see "Projects now"), and `affinity`: the project homes, the pins, each recent session's account and reason by session key, each project's use in both windows (`projects`) and the folder of each listed root session (`session_projects`); `project_of` maps every listed folder to its project (a git worktree to its main repository's folder), and a project in `projects` carries its worktrees' own figures in `worktrees` |
| GET | `/history?range=24h\|7d\|30d\|90d` | utilization, active account and tokens over time |
| GET | `/transcripts?range=7d\|30d` | the transcript store over the window: root sessions with their subagents, tokens by model and advisor tokens; no account, never part of `/status` or `/history` |
| GET | `/outlook` | the look-ahead for the weekly and 5-hour windows, each account's weekly handoff in the balancer's order (`week.accounts`), the same at each method's pace (`week.by_method`), and the measured work pace |
| POST | `/run` | one balancer tick now |
| POST | `/recheck?auth_file=…` | probe one account (or every account) now |
| POST | `/pin` | body `{"kind": "folder"\|"session", "key": …, "account": …}` pins a folder or a main session to an account; an empty `account` removes a pin set on the page. The names are in the body, never in the URL. Answers with the status |
| POST | `/rebalance` | body `{"apply": false}` (the default) answers with the plan, `{"apply": true}` carries it out: `{"applied", "pinned", "plan": [{"project", "from", "to"}], "accounts": [{"account", "state", "share", "projects"}]}`: every project without a folder pin, `from == to` for one that stays; `accounts` says how each account took part (`usable`, `detour` or `full`, its share of the room, the projects left on it) |
| GET | `/credentials` | the Claude credentials CPA lists |

## Read socket

A program of the same user reads the balancer without CPA's management key, which can change CPA: the
plugin answers four reads on a Unix socket beside the state file,
`~/.cli-proxy-api/cpa-balancer/read.sock` by default, from version 0.3.0 on.

```bash
curl -s --unix-socket ~/.cli-proxy-api/cpa-balancer/read.sock http://balancer/usage
```

| Path | |
|---|---|
| `/usage` | the small view below |
| `/status`, `/outlook`, `/history?range=24h\|7d\|30d\|90d` | the same bodies as the management API's, from the same kept views |

`/usage` holds no address and no auth file name:

```json
{
  "generated_at": "2026-12-01T10:00:00Z",
  "accounts": [{
    "provider": "claude", "name": "alpha", "held": false,
    "windows": [
      {"minutes": 10080, "used": 61, "cap": 98, "ends": "2026-12-03T12:00:00Z", "per_hour": 1.1},
      {"minutes": 300, "used": 40, "cap": 95, "ends": "2026-12-01T13:00:00Z", "per_hour": 20}
    ],
    "reset_right": "2026-12-05T08:00:00Z",
    "projects": [{"name": "shop", "active": true, "folders": ["-Users-me-Projects-shop"]}]
  }],
  "ahead": [{"provider": "claude", "minutes": 10080, "used": 65, "verdict": "out",
    "runs_out": "2026-12-02T06:00:00Z", "refill": "beta", "refill_at": "2026-12-02T16:00:00Z"}]
}
```

- `held`: CPA gives the account no work now. `cap`: where work moves to another account; the week's is the
  final cap, after every reserve is released. A window without `ends` does not run. The Fable limit is not in
  it (`/status` has it).
- `per_hour` is percent an hour with idle hours counted: over the last 24 hours for the week, over the window
  so far for the 5 hours (and for a week without 2 hours of history). Absent when neither can tell.
- `projects` work where they are pinned, else at their home, else where they were served last; `active` ones
  had use in the last 5 hours. `folders` are Claude Code's names of the project's directories, worktrees too.
- `ahead` looks at all accounts together, as `/outlook` does (see "Look-ahead"); empty with one account.

Who can read, and what:

- The folder must be this user's and 0700, or the socket does not open; the socket is 0600. The kernel is asked
  who connected, and another user is not served.
- Only `GET` of these four paths is answered. The socket has a route table of its own, so no route that
  changes something can be reached through it. A read has no body.
- A request may take 5 seconds to arrive and 30 to answer, its header 4 KB (net/http reads up to 4 KB more), one
  request a connection, 16 connections at once; more wait.
- It opens with the balancer's loop and is removed when CPA stops or replaces the plugin. A socket left by a
  CPA that was killed is replaced; one that is served, or another file of that name, is left alone. When it
  cannot open, the log says why once, the balancer goes on, and it is tried again every 30 seconds.
- A socket's path holds 104 bytes on macOS (108 on Linux): with a longer `state_path` it does not open.

## License

MIT, see [LICENSE](LICENSE). The page bundles [uPlot](https://github.com/leeoniya/uPlot)
(MIT, its license is `internal/web/assets/LICENSE`). The plugin builds against
CLIProxyAPI's plugin API (MIT) and uses `gopkg.in/yaml.v3` (MIT and Apache-2.0) and
`golang.org/x/sys` (BSD-3-Clause).
