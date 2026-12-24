.PHONY: build vet fmt tidy lint lint-web-assets test test-two-uids test-integration \
	test-integration-group-1 test-integration-group-2 test-integration-group-3 test-integration-group-4 \
	integration-group-4-packages integration-groups-check test-integration-postgres test-integration-postgres-floor \
	sqlc-generate sqlc-check sqlc-install \
	contracts-generate contracts-check contracts-compat eval-triage eval-live-import lint-skills pi-catalog pi-relay-requests \
	pi-extension-data pi-extension-test dev \
	web-typecheck web-lint web-check-dto-types web-test web-build web-check dist \
	verify-control-plane-image

build:
	go build ./...

vet:
	go vet ./...

fmt:
	@files="$$(gofmt -l .)"; \
	if [ -n "$$files" ]; then \
		echo "gofmt needs to be run on:"; \
		echo "$$files"; \
		exit 1; \
	fi

tidy:
	go mod tidy

lint:
	golangci-lint run ./...
	go run ./tools/lint/narvichecks ./...
	# NOTE: this pass uses the DEFAULT build context, so any file behind a
	# build tag is absent from it and is analyzed by nothing. Exactly one
	# non-test file in this repo is tagged today
	# (internal/adapters/inbound/webui's embed file, //go:build
	# web_assets) and it SHIPS in the release binary -- so it is covered
	# by lint-web-assets below, which `dist` depends on, rather than here:
	# the tag does not compile until `make web-build` has produced the
	# bundle, and `make lint` must keep working in a checkout with no node.

test:
	go test -race ./...

# test-two-uids runs, as root, the tests that need sandbox-agent (root)
# and the agent runtime (another uid) to be two users (technical plan
# §30.5): only then can a test tell a write sandbox-agent's git made from
# one the runtime's made, or a hook that ran as root from one that ran as
# the runtime. The tests that fill a disk run here too: root can mount a
# small one of their own. Each package's test binary is built, with the integration
# build tag, as the invoking user and run under sudo with
# NARVI_TEST_REQUIRE_TWO_UIDS=1, so a test that cannot get two uids fails
# instead of skipping. The binary
# lists the tests TWO_UID_TESTS names (-test.list): none is a failure, and
# so is any of them that did not print its own PASS line, a SKIP
# included. CI's checks job runs it on Linux; under a plain `go test`
# those tests skip.
TWO_UID_PACKAGES := ./internal/sandboxagent/gitdir ./internal/sandboxagent/gitclone ./internal/sandboxagent/boot ./internal/sandboxagent/piproc ./cmd/sandbox-agent
TWO_UID_TESTS := ^(TestPlantedSymlink_|TestTwoUID_|TestFullDisk_)

test-two-uids:
	@set -eu; dir="$$(mktemp -d)"; trap 'sudo rm -rf "$$dir"' EXIT; \
	mkdir "$$dir/home"; \
	for pkg in $(TWO_UID_PACKAGES); do \
		bin="$$dir/$$(basename "$$pkg").test"; \
		go test -c -race -tags=integration -o "$$bin" "$$pkg"; \
		names="$$("$$bin" -test.list '$(TWO_UID_TESTS)')"; \
		if [ -z "$$names" ]; then echo "$$pkg: no test matches $(TWO_UID_TESTS)"; exit 1; fi; \
		status=0; \
		(cd "$$pkg" && sudo env NARVI_TEST_REQUIRE_TWO_UIDS=1 HOME="$$dir/home" PATH="$$PATH" \
			"$$bin" -test.run '$(TWO_UID_TESTS)' -test.v -test.count=1) > "$$bin.log" 2>&1 || status=$$?; \
		cat "$$bin.log"; \
		if [ "$$status" -ne 0 ]; then echo "$$pkg: the two-uid tests failed"; exit 1; fi; \
		for name in $$names; do \
			grep -q "^--- PASS: $$name (" "$$bin.log" || { echo "$$pkg: $$name did not pass"; exit 1; }; \
		done; \
	done

# test-integration runs with -p 1 (serialize package test binaries) --
# deliberately, not for correctness but for HOST RESOURCE CONTENTION: every
# DB-touching package spins up its own throwaway Postgres container via
# testcontainers-go (each package's own newTestPool/newTestPoolPair helper,
# ~20 of them repo-wide). internal/adapters/inbound/httpapi's own
# integration suite -- by far the heaviest single-package container churn
# in the repo, at the time these CI hangs happened -- used to spin one up
# per test function (~170 of them); it now starts exactly ONE for its
# whole test binary instead (see internal/adapters/inbound/httpapi/
# sharedpool_integration_test.go's own top doc comment), which is why
# group 1 below (httpapi alone) no longer needs the same PEAK-load
# reasoning this comment originally documented it for -- it is kept at
# -p 1 anyway simply because -p has no effect on a single package.
# Three separate CI runs (30831633470, 30834918806, 30838285218 -- see
# fix/sse-broadcast-race's own commit history), from BEFORE that change,
# each hung for the full Go 10-minute test-binary panic timeout on a
# DIFFERENT testcontainers-go internal call (ContainerStart, then
# wait.(*LogStrategy).WaitUntilReady, then wait.(*HostPortStrategy).
# WaitUntilReady/Exec) -- three genuinely different code paths, all
# inside the same third-party library's own Docker-daemon-facing
# machinery, all in the SAME package (httpapi). A per-call
# context.WithTimeout and, later, an independent goroutine-plus-watchdog
# race (see sharedpool_integration_test.go's own startSharedTestContainer
# doc comment, formerly httpapi_integration_test.go's own newTestPool)
# were each verified, directly and locally, to correctly bound this exact
# call in isolation -- yet the SAME construct still failed to cut the
# call off in real CI. The common thread across all three is HOST-LEVEL
# contention, not a single fixable call site: by default `go test ./...`
# runs multiple packages' own test binaries concurrently (bounded by
# GOMAXPROCS), each spinning up its own container(s) via the SAME Docker
# daemon on the SAME constrained runner, under -race's own substantial
# CPU/memory overhead on top -- plausibly severe enough, in aggregate, to
# make even independent per-process timers unreliable, not just Docker
# itself slow. -p 1 trades a longer, fully-serialized wall-clock run for
# dramatically lower PEAK concurrent Docker/host load, directly targeting
# that shared root cause rather than another per-call timeout mechanism
# -- still the right default for the OTHER ~19 packages in this target,
# even though httpapi's own contribution to that peak is now much smaller.
test-integration:
	go test -tags=integration -race -p 1 ./...

# test-integration-group-N -- CI (.github/workflows/ci.yml) runs these four
# targets as separate matrix legs on separate runner VMs (each with its own,
# uncontended Docker daemon) instead of one `test-integration` on a single
# runner, to claw back the wall-clock `-p 1` gave up above WITHOUT
# reintroducing the same-host container contention that caused the hangs
# -p 1 fixed in the first place. See ci.yml's own comment on the
# `test-integration` job for how the four were balanced and the timings that
# rests on. Three packages run alone, on budgets of their own (see "Time
# budgets" below): httpapi in group 1, sessionactor in group 2, the postgres
# adapter in group 3.
#
# Every other package runs at -p 2, in whichever group it is. This was
# verified, not assumed: the group 3 of August 2026 ran 5 independent real
# CI repeats at -p 2 (4m56s-5m13s, vs. a 7m32s -p 1 baseline -- a consistent
# ~33% improvement) with zero hang recurrence before this was extended to
# the other groups, which rest on that result plus the per-VM isolation of
# the legs (only WITHIN-group contention is still possible at -p 2). If a
# hang symptom (a "test timed out" panic, at go test's default 10 minutes or
# at a package's own budget) resurfaces on one group, that's a real signal
# this extension went too far for that group's own package mix -- drop that
# one group back to -p 1 rather than reverting all of them.
#
# INTEGRATION_GROUP_1 and _2 are short, explicit lists -- the packages heavy
# enough to matter for balancing. Group 4 is every other package that holds a
# file the integration tag adds or removes (integration-group-4-packages),
# computed from `go list` with and without the tag (test/resilience, for
# instance, only exists as a package at all under it), so a package that
# gains its first integration test is covered, in group 4, the moment it
# does. A package the tag does not change is left to CI's checks job, whose
# `make test` runs it whole: its test binary is the same with and without
# the tag, so a leg would only run the same tests again.
# integration-groups-check holds the recipes to that: between checks and the
# legs, every test runs.
INTEGRATION_MODULE := github.com/narvidev/narvi

# The packages that run alone in their group.
INTEGRATION_HTTPAPI := $(INTEGRATION_MODULE)/internal/adapters/inbound/httpapi
INTEGRATION_SESSIONACTOR := $(INTEGRATION_MODULE)/internal/app/sessionactor

# go test starts the packages in the order they are listed: the longest
# first, so that none is left to run by itself at the end.
INTEGRATION_GROUP_1 := \
	$(INTEGRATION_MODULE)/cmd/sandbox-agent \
	$(INTEGRATION_MODULE)/internal/adapters/outbound/opencode \
	$(INTEGRATION_MODULE)/test/resilience \
	$(INTEGRATION_MODULE)/internal/adapters/inbound/auth \
	$(INTEGRATION_MODULE)/internal/app/imagebuild

INTEGRATION_GROUP_2 := \
	$(INTEGRATION_MODULE)/internal/app/decisioninbox \
	$(INTEGRATION_MODULE)/controlplane \
	$(INTEGRATION_MODULE)/internal/app/identitylink \
	$(INTEGRATION_MODULE)/internal/app/requeststore \
	$(INTEGRATION_MODULE)/internal/app/reviewtriage \
	$(INTEGRATION_MODULE)/internal/app/outboxworker \
	$(INTEGRATION_MODULE)/internal/app/actorauthz \
	$(INTEGRATION_MODULE)/internal/app/reconciler

# The review bench's live OpenCode executor runs in group 3, before the
# postgres adapter's suite, verbosely: its two tests on the pinned binary
# (TestReadOnlyProfile_OnThePinnedOpenCode,
# TestProjectConfigPrecedence_OnThePinnedOpenCode) settle what the
# read-only profile rests on, and the leg's log is where what they found
# is read. ci.yml installs what it needs, ripgrep, in that leg alone.
INTEGRATION_EVAL_LIVE := $(INTEGRATION_MODULE)/internal/evalbench/opencodelive

# Every package a group names: of the rest, group 4 runs those the tag
# changes, the lines two go lists do not share. A go list that fails fails
# the target, instead of leaving it a shorter list.
INTEGRATION_NAMED = $(INTEGRATION_HTTPAPI) $(INTEGRATION_GROUP_1) \
	$(INTEGRATION_SESSIONACTOR) $(INTEGRATION_GROUP_2) \
	$(INTEGRATION_EVAL_LIVE) $(INTEGRATION_POSTGRES)
INTEGRATION_LIST_FILES := -f '{{.ImportPath}} {{.GoFiles}} {{.CgoFiles}} {{.TestGoFiles}} {{.XTestGoFiles}}' ./...
INTEGRATION_GROUP_4_PACKAGES = both="$$(go list $(INTEGRATION_LIST_FILES) && go list -tags=integration $(INTEGRATION_LIST_FILES))" && \
	printf '%s\n' "$$both" | sort | uniq -u | cut -d' ' -f1 | sort -u | grep -vxF $(addprefix -e ,$(INTEGRATION_NAMED))

# Time budgets. go test's -timeout panics a test binary that runs past it,
# and the groups here read that panic as a hang -- which it is only while a
# green run of the package stays well inside its budget. So a package whose
# slowest green CI run takes more than half of go test's default 10 minutes
# gets a budget of its own: twice that run, rounded up to a whole five
# minutes, in a go test of its own, so that the packages beside it keep the
# default. Once a green run takes more than half of a budget, the panic stops
# meaning a hang: make the suite faster or split it, measure again, and only
# then move the budget, with the new numbers here.
#
# Slowest green runs, over the eight CI runs ci.yml's comment on the
# `test-integration` job names (2026-12-23), against each package's budget,
# with the slowest of 2026-10-04 to 2026-10-06, which set the budgets:
#
#                                        2026-12-23   2026-10      budget
#   internal/adapters/outbound/postgres  862 s        559 s        20m
#   internal/app/sessionactor            537 s        338 s        15m
#   internal/adapters/inbound/httpapi    528 s        310 s        15m
#   cmd/sandbox-agent                    361 s        140 s        10m (default)
#   internal/app/decisioninbox           341 s        220 s        10m
#   controlplane                         256 s        183 s        10m
#   internal/adapters/outbound/opencode  212 s        203 s        10m
#   every other package                  158 s        125 s        10m
#
# internal/domain/autoapproval, 505 s here and 576 s in the checks job, is
# left out: its two grid tests now run split in parallel subtests.
#
# The first five are past half of their budget. No budget moved with these
# numbers: by the rule above, making the suite faster or splitting it comes
# first. The floor job's runs of a few of sessionactor's and controlplane's
# tests (59 s and 17 s at most) keep the default.
HTTPAPI_SUITE_TIMEOUT := 15m
SESSIONACTOR_SUITE_TIMEOUT := 15m

# In each group, every go test runs whatever the ones before it do, and the
# leg fails if any fails.
#
# Group 1: httpapi alone, on its own budget, then the group's packages.
test-integration-group-1:
	status=0; \
	go test -tags=integration -race -p 1 -timeout $(HTTPAPI_SUITE_TIMEOUT) $(INTEGRATION_HTTPAPI) || status=1; \
	go test -tags=integration -race -p 2 $(INTEGRATION_GROUP_1) || status=1; \
	exit $$status

# Group 2: the group's packages, then sessionactor alone, on its own budget.
test-integration-group-2:
	status=0; \
	go test -tags=integration -race -p 2 $(INTEGRATION_GROUP_2) || status=1; \
	go test -tags=integration -race -p 1 -timeout $(SESSIONACTOR_SUITE_TIMEOUT) $(INTEGRATION_SESSIONACTOR) || status=1; \
	exit $$status

# Group 3: the live OpenCode executor's package, verbosely
# (INTEGRATION_EVAL_LIVE), then the postgres adapter's suite alone
# (test-integration-postgres).
test-integration-group-3:
	status=0; \
	go test -tags=integration -race -v $(INTEGRATION_EVAL_LIVE) || status=1; \
	$(POSTGRES_SUITE_TEST) || status=1; \
	exit $$status

# Group 4: every package the integration tag changes and no other group names.
test-integration-group-4:
	@pkgs="$$($(INTEGRATION_GROUP_4_PACKAGES))" || exit 1; \
	go test -tags=integration -race -p 2 $$pkgs

integration-group-4-packages:
	@$(INTEGRATION_GROUP_4_PACKAGES)

# integration-groups-check fails unless CI's checks job and its four legs
# together run every test that `go test ./...` and `go test
# -tags=integration ./...` would, none filtered out, and the legs run no
# package twice. It reads what runs off the commands the targets run
# (make -n), not off the lists above, so a package a list names and no
# command runs is reported as CI would leave it: not run.
#
# A package may be in no leg only if checks runs the very same tests: every
# package and file its test binary is built from, dependencies included, is
# the same with and without the tag. That is compared here on its own, not
# taken from how group 4 picks its packages.
integration-groups-check:
	@set -eu; dir="$$(mktemp -d)"; trap 'rm -rf "$$dir"' EXIT; \
	for line in 'group: [1, 2, 3, 4]' 'run: make test-integration-group-$${{ matrix.group }}' 'run: make test'; do \
		grep -qxF "        $$line" .github/workflows/ci.yml || \
			{ echo "ci.yml no longer holds the line '$$line', which runs the tests this check counts on: update the check with it"; exit 1; }; \
	done; \
	unit="$$($(MAKE) --no-print-directory -n test)"; \
	[ "$$unit" = 'go test -race ./...' ] || { echo "make test is no longer every test of every package, which the legs rest on: $$unit"; exit 1; }; \
	$(MAKE) --no-print-directory -n test-integration-group-1 test-integration-group-2 test-integration-group-3 test-integration-group-4 > "$$dir/recipes"; \
	grep -o 'go test [^;|&]*' "$$dir/recipes" > "$$dir/commands"; \
	if grep -E -e ' --?(run|skip|short|list)([ =]|$$)' "$$dir/commands"; then echo "a group runs only part of its packages' tests (above)"; exit 1; fi; \
	grep -qE ' \$$pkgs *$$' "$$dir/commands" || { echo "group 4 no longer runs the packages integration-group-4-packages prints"; exit 1; }; \
	tr ' ' '\n' < "$$dir/commands" | grep '^$(INTEGRATION_MODULE)' > "$$dir/run"; \
	$(MAKE) --no-print-directory -s integration-group-4-packages >> "$$dir/run"; \
	go list -tags=integration ./... > "$$dir/all"; \
	sort "$$dir/run" > "$$dir/run.sorted"; sort "$$dir/all" > "$$dir/all.sorted"; \
	uniq -d "$$dir/run.sorted" > "$$dir/bad"; comm -13 "$$dir/all.sorted" "$$dir/run.sorted" >> "$$dir/bad"; \
	if [ -s "$$dir/bad" ]; then \
		cat "$$dir/bad"; echo "the groups run these twice, or they are no package: see INTEGRATION_NAMED"; exit 1; \
	fi; \
	comm -23 "$$dir/all.sorted" "$$dir/run.sorted" > "$$dir/unit-only"; \
	built='{{.ImportPath}}{{"\t"}}{{.GoFiles}} {{.CgoFiles}}'; \
	go list -deps -test -tags=integration -f "$$built" $$(cat "$$dir/unit-only") > "$$dir/built"; \
	go list -e -deps -test -f "$$built" $$(cat "$$dir/unit-only") >> "$$dir/built"; \
	sort "$$dir/built" | uniq -u | cut -f1 | sort -u > "$$dir/bad"; \
	if [ -s "$$dir/bad" ]; then \
		grep '^$(INTEGRATION_MODULE)' "$$dir/bad" || cat "$$dir/bad"; \
		echo "the integration tag changes what these are built from, and they are, or are part of, the tests of a package no leg runs, so checks does not run the same tests: name that package in a group (INTEGRATION_NAMED)"; exit 1; \
	fi; \
	echo "of $$(wc -l < "$$dir/all" | tr -d ' ') packages, the 4 integration groups run $$(wc -l < "$$dir/run" | tr -d ' '), each once; the other $$(wc -l < "$$dir/unit-only" | tr -d ' ') are the same with and without the integration tag, and checks runs them"

# test-integration-postgres runs the postgres adapter's suite
# (internal/adapters/outbound/postgres) alone, with a time budget of its own,
# POSTGRES_SUITE_TIMEOUT. CI runs it in group 3's leg, on Postgres 17, and in
# test-integration-postgres-floor, on the floor.
#
# Why alone. Its plan tests and migration tests made it the heaviest package
# after httpapi, and it grew fast. In group 4, at -p 2 beside whatever other
# package was running, it took 136-165 s on 2026-10-03 and 380-521 s by
# 2026-10-06; then 603 s on main at 13d06ff (CI run 37494268063), where go
# test's default 10-minute budget killed it mid-test -- not hung, slow -- as
# it had once already on that commit's own pull request (run 37443723157).
# Alone on a runner, as the floor job runs it on Postgres 16, the same suite
# took 439-559 s. So it left group 4 for group 3's leg, where it runs alone.
# Not a fifth leg: the default branch's ruleset requires the four
# test-integration legs by name.
#
# Why this budget. POSTGRES_SUITE_TIMEOUT follows the rule under "Time
# budgets" above. Alone, after migrated templates
# (sharedpool_integration_test.go's migratedDatabase) cut the suite, it took
# 370 s and 486 s on Postgres 17 (group 3's leg) and 487 s and 392 s on 16
# (the floor job), CI runs 37508303728 and 37518094978; before them, up to
# 559 s on 16 (run 37473730187). Twice 559 s is 18.6 minutes: 20 minutes,
# which a hang still reaches long before the job's own six-hour limit.
INTEGRATION_POSTGRES := $(INTEGRATION_MODULE)/internal/adapters/outbound/postgres
POSTGRES_SUITE_TIMEOUT := 20m
POSTGRES_SUITE_TEST = go test -tags=integration -race -p 1 -timeout $(POSTGRES_SUITE_TIMEOUT) $(INTEGRATION_POSTGRES)

test-integration-postgres:
	$(POSTGRES_SUITE_TEST)

# test-integration-postgres-floor runs, on the oldest Postgres server the
# control plane boots against (platform.MinPostgresServerVersionNum,
# technical plan §5.1), the suites that exercise what differs between server
# versions: the postgres adapter's whole suite (every store's queries and
# every migration, up and down), the lock connection's tests
# (pg_terminate_backend's waiting form, the keepalive settings it asks the
# server for), and boot's own reads of the server (the version check, the
# migrations, the connection budget's reserved_connections, and the routes
# subcommand, which checks the version before building the router). Every other
# Postgres-backed suite runs on postgres:17-alpine alone, the tested version
# (docs/PRODUCTION_CHECKLIST.md item 13). Those three packages' tests read
# the image from NARVI_TEST_POSTGRES_IMAGE, the boot test fails if the
# server it reached is not the major the image names, and internal/ops
# checks that this image names the floor's major. CI runs this target as a
# job of its own (.github/workflows/ci.yml). The adapter's suite runs here on
# test-integration-postgres's budget, POSTGRES_SUITE_TIMEOUT, which this
# job's own runs size as well as group 3's.
POSTGRES_FLOOR_IMAGE := postgres:16-alpine

test-integration-postgres-floor:
	NARVI_TEST_POSTGRES_IMAGE=$(POSTGRES_FLOOR_IMAGE) $(POSTGRES_SUITE_TEST)
	NARVI_TEST_POSTGRES_IMAGE=$(POSTGRES_FLOOR_IMAGE) go test -tags=integration -race -run '^TestLockHolder_' \
		$(INTEGRATION_MODULE)/internal/app/sessionactor
	NARVI_TEST_POSTGRES_IMAGE=$(POSTGRES_FLOOR_IMAGE) go test -tags=integration -race -v -run '^(TestPostgresPreflight_|TestRunRoutesCommand_)' \
		$(INTEGRATION_MODULE)/controlplane

# dev is a LOCAL DEV convenience only (docker-compose.dev.yml), distinct
# from the self-host production story (§12.1: "one binary + Postgres") —
# this just brings up a throwaway local Postgres and runs `narvi serve`
# against it. Every env var below is an obviously-fake, dev-only value
# supplied inline by this recipe so platform.Load() (internal/platform/
# config.go) succeeds: the 3 HMAC secrets, the GitHub OAuth credentials,
# the GitHub webhook secret + bot handle (Step 32, "GitHub ingress") and the
# GitHub bot token (Step 35, "outbox delivery"),
# NARVI_PUBLIC_BASE_URL (matches config.go's own defaultHTTPAddr, ":8080"),
# NARVI_TOKEN_ENCRYPTION_KEY (a real base64 encoding of exactly 32 random
# bytes -- Load() rejects anything else for AES-256-GCM), one signup
# allowlist mechanism (NARVI_ALLOWED_GITHUB_ORGS, satisfying Load()'s
# OR-of-three-allowlists requirement), the Modal base URL/auth token
# (a syntactically valid URL with a real host, but nothing actually
# listens there -- spawning a real sandbox locally needs further setup;
# this only restores "make dev boots", not "make dev's Modal calls work"),
# and Step 34's own Linear webhook secret/OAuth credentials/default repo
# (also placeholders -- nothing actually verifies a Linear webhook
# signature or exchanges a Linear OAuth code locally either), and
# (Step 33, "Slack ingress") the Slack signing secret/bot token pair --
# nothing actually listens for any of these locally, so a real Slack/
# Linear webhook or chat.postMessage/OAuth exchange still needs further
# setup, same caveat as Modal.
# Config.Load() still requires every one of these unconditionally in Go —
# nothing is made "optional in development" there.
# §30.4 ("sandbox capability: GitHub App read-only installation tokens")
# adds NARVI_GITHUB_APP_ID/NARVI_GITHUB_APP_PRIVATE_KEY: a fixed, test-only
# 2048-bit RSA key (base64-encoded PEM, never used against any real GitHub
# App -- the identical placeholder internal/platform/config_test.go's own
# testGitHubAppPrivateKeyPEM uses) so Load() succeeds locally. Nothing
# actually mints a real installation token against this placeholder --
# spawning a sandbox that needs one locally needs a real GitHub App
# configured, same caveat as Modal/Slack/Linear above.
# Step 58 ("uploads, blob storage & the in-sandbox download_file tool",
# §28.7) adds the NARVI_OBJECT_STORE_* block, pointed at
# docker-compose.dev.yml's own objectstore service (versity/versitygw,
# replacing MinIO -- see that file's own comment): the root user/password/
# bucket here match that file's own ROOT_ACCESS_KEY/ROOT_SECRET_KEY and its
# own self-provisioned bucket name EXACTLY -- unlike every credential
# above, these are not placeholders, uploads actually work end to end
# against this local objectstore service. NARVI_OBJECT_STORE_USE_PATH_STYLE
# is required true for it (§28.7's own path-style toggle, same requirement
# MinIO-style backends generally have).
dev:
	docker compose -f docker-compose.dev.yml up -d --wait
	NARVI_STAGE=development \
	NARVI_DATABASE_URL=postgres://narvi:narvi@localhost:$${NARVI_DEV_PG_PORT:-5432}/narvi?sslmode=disable \
	NARVI_HMAC_SANDBOX_SECRET=dev-only-insecure-sandbox-secret \
	NARVI_HMAC_BOTS_SECRET=dev-only-insecure-bots-secret \
	NARVI_HMAC_WEBHOOK_SECRET=dev-only-insecure-webhook-secret \
	NARVI_GITHUB_CLIENT_ID=dev-github-client-id-placeholder \
	NARVI_GITHUB_CLIENT_SECRET=dev-github-client-secret-placeholder \
	NARVI_GITHUB_WEBHOOK_SECRET=dev-only-insecure-github-webhook-secret \
	NARVI_GITHUB_BOT_HANDLE=narvi-bot \
	NARVI_GITHUB_BOT_TOKEN=dev-github-bot-token-placeholder \
	NARVI_PUBLIC_BASE_URL=http://localhost:8080 \
	NARVI_TOKEN_ENCRYPTION_KEY=X4x5GAK5D4bwFxg5fEzToXLfPfe2XwZp8U3CR/Pl1Z4= \
	NARVI_ALLOWED_GITHUB_ORGS=dev-org-placeholder \
	NARVI_MODAL_BASE_URL=http://localhost:9999 \
	NARVI_MODAL_AUTH_TOKEN=dev-modal-token-placeholder \
	NARVI_LINEAR_WEBHOOK_SECRET=dev-linear-webhook-secret-placeholder \
	NARVI_LINEAR_CLIENT_ID=dev-linear-client-id-placeholder \
	NARVI_LINEAR_CLIENT_SECRET=dev-linear-client-secret-placeholder \
	NARVI_LINEAR_DEFAULT_REPO_NAME=narvi \
	NARVI_LINEAR_DEFAULT_REPO_URL=https://github.com/narvidev/narvi \
	NARVI_SLACK_SIGNING_SECRET=dev-slack-signing-secret-placeholder \
	NARVI_SLACK_BOT_TOKEN=dev-slack-bot-token-placeholder \
	NARVI_ANTHROPIC_API_KEY=dev-anthropic-api-key-placeholder \
	NARVI_INTENT_CLASSIFIER_PROVIDER=anthropic \
	NARVI_INTENT_CLASSIFIER_MODEL=claude-haiku-4-5 \
	NARVI_PI_DEFAULT_MODEL=anthropic/claude-haiku-4-5 \
	NARVI_OBJECT_STORE_ENDPOINT=http://localhost:$${NARVI_DEV_OBJSTORE_PORT:-9000} \
	NARVI_OBJECT_STORE_REGION=us-east-1 \
	NARVI_OBJECT_STORE_BUCKET=narvi-dev-uploads \
	NARVI_OBJECT_STORE_ACCESS_KEY_ID=narvi \
	NARVI_OBJECT_STORE_SECRET_ACCESS_KEY=narvi-dev-secret \
	NARVI_OBJECT_STORE_USE_PATH_STYLE=true \
	NARVI_GITHUB_APP_ID=999999 \
	NARVI_GITHUB_APP_PRIVATE_KEY=LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQpNSUlFcEFJQkFBS0NBUUVBMlozYVRnSXR6cE1YaXd0UVZGZW16VlZsd0JYY1E1RUJ1UUNnT281SG1tNnpyV25DCjliR0xUSzF4S1I1eFVqLy9Rck9taXJBb25lZlB3QmhnVmloTXpoL1NYMHpPOUgvWWhiS3F5aVVsRHI3ck0vMlYKMDZhVWxFdEtLcEZwbWVDemNSaUtPaGFTeWt1Q09XYVJzQWpWMzFSUGVVTi9MaVl6VUswTmlhL2piU05BRENYQwp3MzJKUjh0TmE1U1VwOFJ6amJkdWdUd0EvT1l4SXZTNmZSTnYvM0lWUXVBSGZaTFhHTmFhZGt3KzBPem1LY2x3Ck9NQmZZejRYRjdzOHFGOWR5eFhscm84eTNZak1COGcxYXJBcG9IeExyVlZ5S0xmN3h6VWJ3cG1uTW9QS2NKanYKMXN4bG5BMFhWcEwrZk1RN3RoV3dkOUZuSDBpOS8vcCs0c0dmeXdJREFRQUJBb0lCQUNIUngyQ0NOQzQ3YTlnLwpETi9lczF5TDNnRkpKRzhYdFFYVVZCSmxsRGtxNVIrWkpTUmIwRU05WFMyL3ZtckM2VityWGNHRitQbjVVYThQCjJzRHBDRzZzUVZ4d0ttV1RETXBTWnZwOVpWSHlWOGsvcXE0MjREWmZzUW9HaVR2UjBQRk5tQVhKQmswTUNSUDAKbmNXV3llNG9ReVdjV01LS1MwVkpiNllyUUpQd01lYVpwbkxEUGsvUDFhZnZyVkxHMG81SXRZNUxGa1dHaVdTYgpDbCtwOERGbytSWlFmVW1ERzdEY2hPWHIvZTJvd1NEODFIV2N3SXlzUlZxcGxPL3d4M2xuMjJIaUR5dVVxWTN4CmNQS2w5RHZ6c0I1NzZVU09MS0IvSGkvTjNIemc1bCt2V1MzZVZYeXovWlZYRnkrY3NkVkV6eG03QjA4QWlZK1UKRmo3Q3hjRUNnWUVBLzVDMkRWazMwQXUzRElYTnpxalFXUWJYV3BsWG5MNFU1NUJsUExYSWt3QlRHVU4rNFlOMQppQUNOM00wMUkyVnRHQ1B4a2pVbTg1WWxMc2tJYitaNGpyeW9NWk5XQzd1dzNyQ01LYit4aCtmZmdpdWNjSnRMClBMWGNsU203NzFBQ2FBT2FOR0R5RkduK3V3UzM5WDZ6MGJvaXIzc1I2NkFkVGx6TzJVYlhDNnNDZ1lFQTJmeWQKemhaYXRaMGxsYnZrcHdTbnozOEd5aWpnQjI1NmNyQ1dBSFo1dmwrVndvZ2Y0ZnllT0tacTFIalZkVSs3cUJOUgpEcGJDYVlkQWEwTXdMdXZ2Ti9jWVROVkpYUlM2S2ZOL3ZLUXBFQVFSMXN4L29Rd2s5TW9lbjJoSFoxVnBzM0pCClYrdVk3cDE0bVYxR2JIdjM1V3hQeXdKR1FWdlZiMklVWnNaK25HRUNnWUVBNVYwNUpxM0YyNkJIL3FNdjNLUEIKcWNUc0RsSEZRZFdPNld5OGowb080Mi9OSk1WZzRJQ2RRUnhPTmJhdVZFQTVNd3MvU1pzT2hGdGlyNlNaUCtTMgptbFJURjN0R0pHMmxCWmVwaythSkxKSThGSldUWjdUWVIzcG9xQzYyanNkZUFZQUtLNncrVjNmeHVHTTV2c2lpCkZqNVoxdWc3WXg5bWJlZjVkU09RNk5VQ2dZQlBWRGx4aUgwV1hzd1F3OElnYmZkTDhlUmNxYWR0ek96TzFDaWkKbm5zTHB1bHZVKzZXWlVLSFJ6alZmZXZndDFXSmd3NGFpdzdSTEtGcTU1YWZYTWsveXJLVE00TnhWbHV4YktYdAoxcWdDNWhnLzNVZ05LY2hCTlZVVG1mVnlTNGtkL3RSODFJWmhQL2xsaHFaY1VIa1VpdWcyN3VyMldoOUFXNmNsCkI5T0h3UUtCZ1FEekt2YzMvWDZ6NzdMeUFqb1BIZUpIbXQyL2tSWllJQjNmUUlsRkg0R3JoVUg1TXdLNklIeUkKWGxPUU53ZHVwdm5QaXlHS0dYeUwvcHJSVGdxQXpGMUFPNW0xWG8wVlJnMVZTeGp6Y1RPTU0zVGpnYU5GYmlMdwpreUovZjlhdzhrUTU2RFA2OWlzV1BKaVUyQko1blZLUTJPVEJwSHNTa2h5eS94amZaT29zbFE9PQotLS0tLUVORCBSU0EgUFJJVkFURSBLRVktLS0tLQo= \
	go run ./cmd/control-plane serve

# contracts-generate regenerates every codegen target under contracts/gen from
# the JSON Schemas under /contracts (§6). Go output uses the go-jsonschema
# tool pinned by go.mod's `tool` directive (no separately-installed binary
# required); TS output uses contracts/scripts/generate-ts.mjs, which requires
# contracts/node_modules to already be installed (`cd contracts && npm ci`).
#
# The go-jsonschema runs are followed by ./tools/contractspatch, which turns
# any DEFINED pointer type go-jsonschema emits for a nullable property with a
# non-basic pointee (v0.23 emitted `type AutomationLastRunAt *time.Time`) into
# a type ALIAS. A defined type whose underlying type is a pointer has an empty
# method set and cannot be given one (Go forbids a pointer receiver base
# type), so such a field never reaches its pointee's own UnmarshalJSON and
# fails to decode any non-null value. Since v0.24 go-jsonschema types nullable
# date-time fields as inline *time.Time, so the patch rewrites nothing in
# today's output and stays as the guard for any other non-basic pointee. See
# that command's package comment for the full writeup;
# contracts/contractstest/restdtos_test.go's TestAutomationRoundTrip and
# TestShadowLedgerSummaryRoundTrip for the behavioral regression tests; and
# contracts/contractstest/genshape_test.go for the structural guard that
# fails if this step is ever skipped. The patch is idempotent, so
# contracts-check's regenerate-and-diff stays clean.
contracts-generate:
	go tool go-jsonschema contracts/sandbox-ws/v1/commands.schema.json contracts/sandbox-ws/v1/events.schema.json -p sandboxws -o contracts/gen/go/sandboxws/sandboxws.go
	go tool go-jsonschema contracts/client-ws/v1/protocol.schema.json -p clientws -o contracts/gen/go/clientws/clientws.go
	go tool go-jsonschema contracts/session-config/v1/session-config.schema.json -p sessionconfig -o contracts/gen/go/sessionconfig/sessionconfig.go
	go tool go-jsonschema contracts/rest/v1/dtos.schema.json -p restdtos -o contracts/gen/go/restdtos/restdtos.go
	go run ./tools/contractspatch contracts/gen/go/sandboxws/sandboxws.go contracts/gen/go/clientws/clientws.go contracts/gen/go/sessionconfig/sessionconfig.go contracts/gen/go/restdtos/restdtos.go
	cd contracts && npm run generate

# contracts-check (§9.2/§10 exit criterion "contracts round-trip green") is
# the drift check: snapshot contracts/gen, regenerate everything, fail if
# that changed anything versus the snapshot, then typecheck the TS output
# against contracts/tsconfig.json (which also covers the hand-written
# contracts/typecheck fixtures). Deliberately plain-diff based (not
# git-diff-based) so it works the same whether or not contracts/gen is
# already committed, and regardless of any git wrapper on PATH.
contracts-check:
	@tmp="$$(mktemp -d)" && \
	cp -R contracts/gen "$$tmp/gen-before" && \
	$(MAKE) contracts-generate && \
	if ! diff -ru "$$tmp/gen-before" contracts/gen; then \
		echo "contracts/gen is out of date with the schemas under /contracts (diff above): run 'make contracts-generate' and commit the result"; \
		rm -rf "$$tmp"; \
		exit 1; \
	fi; \
	rm -rf "$$tmp"
	cd contracts && npm run typecheck

# contracts-compat (§6.3, technical plan's "make /contracts a stable
# external API") is the CI gate that FAILS a breaking wire-contract
# change rather than merely reporting one. BASE defaults to the
# merge-base with origin/main -- the CI job (contracts-compat in
# .github/workflows/ci.yml) passes an already-computed BASE sha instead
# (its own comment covers why: a PR's own merge-base moves once, at PR
# open/rebase time, but a push to main needs the PREVIOUS main tip, which
# is a different computation `git merge-base origin/main HEAD` cannot
# make from inside a push event).
#
# `git archive BASE contracts controlplane/testdata/routes.golden | tar -x`
# is the ONLY git operation anywhere in this pipeline, and it lives here,
# in the Makefile, deliberately: tools/lint/narvichecks/execimportban
# forbids "os/exec" anywhere under tools/ (outside the sandbox/outbound
# trees §30.3 already carves out), so tools/contractscompat itself never
# shells out -- it only ever reads two already-extracted directories plus
# two already-identified routes.golden files, both passed in by path.
#
# An empty extracted BASE directory (a botched archive, or BASE resolving
# to a commit that predates /contracts entirely) is a hard error inside
# the tool itself (compat.Compare's own vacuous-pass guard), never
# silently "no findings" -- see tools/contractscompat/compat's own
# package documentation.
contracts-compat:
	@base="$${BASE:-$$(git merge-base origin/main HEAD)}"; \
	tmp="$$(mktemp -d)"; \
	git archive "$$base" contracts controlplane/testdata/routes.golden | tar -x -C "$$tmp"; \
	go run ./tools/contractscompat \
		--base "$$tmp/contracts" --head contracts \
		--routes-base "$$tmp/controlplane/testdata/routes.golden" --routes-head controlplane/testdata/routes.golden; \
	status=$$?; \
	rm -rf "$$tmp"; \
	exit $$status

# eval-triage (§21.5, evals/README.md): writes each review-bench case's
# full diff, git diff <base>...<head> (the compare GitHub serves: Myers,
# a/ and b/ prefixes, renames found, three lines of context), into a temp
# dir with every diff option a git config could change pinned (attributes
# included: no global or system attributes file is read), and has
# narvi-eval recompute every case's triage signals from it with
# production's parsers. CI's fast-checks job runs it. Fails on a commit it cannot read (fetch the
# case's fetchRef first) or on a mismatch; EVAL_TRIAGE_UPDATE=1 rewrites
# the signals instead. git runs here, never in the Go command
# (tools/lint/narvichecks/execimportban).
eval-triage:
	@tmp="$$(mktemp -d)"; status=0; \
	for f in evals/cases/*.json; do \
		id="$$(basename "$$f" .json)"; \
		base="$$(jq -r .base "$$f")"; head="$$(jq -r .head "$$f")"; \
		GIT_ATTR_NOSYSTEM=1 git -c core.attributesFile=/dev/null -c diff.algorithm=myers -c diff.indentHeuristic=true -c diff.srcPrefix=a/ -c diff.dstPrefix=b/ \
			-c diff.noprefix=false -c diff.mnemonicPrefix=false -c diff.relative=false \
			-c diff.renames=true -c diff.renameLimit=0 -c diff.context=3 -c diff.interHunkContext=0 \
			-c diff.suppressBlankEmpty=false -c diff.ignoreSubmodules=none -c core.quotePath=true \
			diff --no-color --no-ext-diff --no-textconv -O/dev/null "$$base...$$head" > "$$tmp/$$id.diff" \
			|| { echo "eval-triage: cannot diff $$id ($$base...$$head); a missing commit is fetched with its fetchRef" >&2; status=1; }; \
	done; \
	if [ $$status -eq 0 ]; then \
		go run ./cmd/narvi-eval triage -diffs "$$tmp" $${EVAL_TRIAGE_UPDATE:+-update}; status=$$?; \
	fi; \
	rm -rf "$$tmp"; \
	exit $$status

# eval-live-import (evals/README.md, "Running a live run") takes the set
# the eval-live workflow's run RUN uploaded into evals/recorded/, for a
# person to commit into the pull request whose head the run measured: gh
# reads GitHub's record of the run and downloads its eval-live-set
# artifact into a temp dir, and narvi-eval live import checks both (the
# run, its workflow, its repository and commit, the set's stamp against
# the current values, the set's files) before replacing evals/recorded/,
# byte for byte. The repository is go.mod's module path, named to both gh
# calls and to the import, never what gh would resolve from the checkout
# (GH_REPO, a remote, a default repository). RUN is read from the
# environment make gives the recipe, never pasted into it, and must be
# digits. gh runs here, never in the Go command
# (tools/lint/narvichecks/execimportban).
eval-live-import:
	@case "$${RUN:-}" in ''|*[!0-9]*) echo "eval-live-import: RUN=<the eval-live workflow run's id> is required, digits only" >&2; exit 2;; esac; \
	repo="$$(sed -n 's|^module github\.com/\([A-Za-z0-9_.-]*/[A-Za-z0-9_.-]*\)$$|\1|p' go.mod)"; \
	[ -n "$$repo" ] || { echo "eval-live-import: go.mod names no github.com/OWNER/NAME module" >&2; exit 2; }; \
	tmp="$$(mktemp -d)"; status=0; \
	gh api "repos/$$repo/actions/runs/$$RUN" > "$$tmp/run.json" \
		&& gh run download "$$RUN" -R "$$repo" -n eval-live-set -D "$$tmp/artifact" \
		&& go run ./cmd/narvi-eval live import -from "$$tmp/artifact" -run "$$RUN" -run-json "$$tmp/run.json" -repo "$$repo" \
		|| status=$$?; \
	rm -rf "$$tmp"; \
	exit $$status

# lint-skills (§46.3) runs the skill linter, narvi-eval skills lint, on its
# passing fixtures: every skill there passes every rule, so a change that
# makes the linter refuse a valid skill fails here. The fixtures that must
# fail, and the bytes of each format, are held by cmd/narvi-eval's tests.
# CI's lint-skills job runs it, advisory.
lint-skills:
	go run ./cmd/narvi-eval skills lint cmd/narvi-eval/testdata/skilllint/pass

# sqlc, pinned here and nowhere else: the version, and the SHA-256 of its
# linux/amd64 release archive, which CI runs. The version is also in the
# header of every generated file, so a bump without `make sqlc-generate`
# fails sqlc-check. The targets below run the sqlc on the PATH, or
# SQLC=<path>, and refuse any other version.
SQLC_VERSION := 1.31.1
SQLC_LINUX_AMD64_SHA256 := 497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354
SQLC ?= sqlc
SQLC_QUERIES := internal/adapters/outbound/postgres/queries
SQLC_OUT := internal/adapters/outbound/postgres/sqlcgen

# sqlc-render generates into $$tmp, from a copy of sqlc's inputs, so a query
# sqlc refuses leaves the working tree as it was.
define sqlc-render
set -eu; \
if [ "$$($(SQLC) version)" != "v$(SQLC_VERSION)" ]; then \
	echo "sqlc v$(SQLC_VERSION) is needed: run 'go install github.com/sqlc-dev/sqlc/cmd/sqlc@v$(SQLC_VERSION)'"; \
	exit 1; \
fi; \
tmp="$$(mktemp -d)"; trap 'rm -rf "$$tmp"' EXIT; \
mkdir -p "$$tmp/$(SQLC_QUERIES)"; \
cp sqlc.yaml "$$tmp/"; cp -R migrations "$$tmp/"; cp $(SQLC_QUERIES)/*.sql "$$tmp/$(SQLC_QUERIES)/"; \
$(SQLC) generate -f "$$tmp/sqlc.yaml"
endef

# sqlc-generate rewrites the Go code sqlc generates from migrations/ and the
# query files, and removes the generated file of a query file that is gone,
# which `sqlc generate` leaves behind.
sqlc-generate:
	@$(sqlc-render); \
	rm -f $(SQLC_OUT)/*.go; \
	cp "$$tmp/$(SQLC_OUT)"/*.go $(SQLC_OUT)/

# sqlc-check fails when the committed code is not what sqlc generates. It
# compares whole directories: `sqlc diff` reads only the files it would
# write, so it passes with the generated file of a deleted query file still
# there. CI's fast-checks job runs it.
sqlc-check:
	@$(sqlc-render); \
	if ! diff -ru $(SQLC_OUT) "$$tmp/$(SQLC_OUT)"; then \
		echo "$(SQLC_OUT) is not what sqlc $(SQLC_VERSION) generates from migrations/ and $(SQLC_QUERIES) (diff above): run 'make sqlc-generate' and commit the result, never edit it by hand"; \
		exit 1; \
	fi

# sqlc-install puts the pinned release binary, checked against its SHA-256,
# in SQLC_BIN_DIR. For CI's linux/amd64 runners only.
sqlc-install:
	@set -eu; : "$${SQLC_BIN_DIR:?set SQLC_BIN_DIR to the directory to install sqlc in}"; \
	tmp="$$(mktemp -d)"; trap 'rm -rf "$$tmp"' EXIT; \
	curl -fsSL --retry 3 -o "$$tmp/sqlc.tar.gz" \
		"https://github.com/sqlc-dev/sqlc/releases/download/v$(SQLC_VERSION)/sqlc_$(SQLC_VERSION)_linux_amd64.tar.gz"; \
	echo "$(SQLC_LINUX_AMD64_SHA256)  $$tmp/sqlc.tar.gz" | sha256sum -c -; \
	mkdir -p "$$SQLC_BIN_DIR"; \
	tar -xzf "$$tmp/sqlc.tar.gz" -C "$$SQLC_BIN_DIR" --no-same-owner sqlc

# pi-catalog (technical plan §45.3, docs/DECISIONS.md)
# writes pi's model catalogue, internal/app/modelcatalog/snapshot.json,
# from the bundled model data of the pi-ai package pinned in
# piruntime/package-lock.json, with no network. It assumes
# `cd piruntime && npm ci --ignore-scripts` has already been run, as
# contracts-generate assumes contracts/node_modules. CI's fast-checks job
# runs it on the pinned Node and fails on any difference, so the file is
# never edited by hand.
pi-catalog:
	node piruntime/catalog/generate.mjs internal/app/modelcatalog/snapshot.json

# pi-relay-requests (technical plan §45.5, docs/DECISIONS.md) records the
# Messages requests the pinned pi-ai sends, with no network, into the test
# data of internal/domain/modelrelay: the model relay refuses a field it does
# not know, so its tests must read what the pinned pi sends today. Same
# prerequisite as pi-catalog. CI's checks job runs it on the pinned Node and
# fails on any difference, so the files are never edited by hand.
pi-relay-requests:
	node piruntime/relay/record.mjs internal/domain/modelrelay/testdata

# pi-extension-data (technical plan §17.2, §45.3, docs/DECISIONS.md)
# writes the data files Narvi's pi extension reads beside its index.ts,
# rendered from the Go values they come from (tools/piextensiondata):
# today piruntime/extension/sentinel-fix-paths.json, §17.2's sentinel-fix
# path patterns (piruntime.SentinelFixEditPatterns). Go only, no network.
# CI's fast-checks job runs it and fails on any difference, so the file is
# never edited by hand; piruntime's TestSentinelPatternsGenerated compares
# it too.
pi-extension-data:
	go run ./tools/piextensiondata piruntime/extension

# pi-extension-test runs the extension's own tests on Node's test runner,
# Node stripping the TypeScript types itself, with no package installed:
# the sentinel fix's path check, its glob matcher against the vector table
# piruntime's Go tests read too, and its tool_call handler. CI's checks
# job runs it on the pinned Node.
pi-extension-test:
	node --test piruntime/extensiontest/*.test.ts

# web-* targets (§12.1, "ui bootstrap"): the frontend's own equivalent of
# vet/lint/test/build above, over web/ (Vite + React + TanStack Query/
# Router) instead of the Go module. Each assumes `cd web && npm ci` has
# already been run -- mirrors contracts-generate/contracts-check's own
# identical assumption about contracts/node_modules (see that target's own
# comment) rather than auto-installing on every invocation.
#
# web-typecheck and web-build both regenerate src/routeTree.gen.ts first
# (web/package.json's own "generate-routes" script, via @tanstack/
# router-cli) -- that file is gitignored and normally produced by Vite's
# own dev/build lifecycle, but tsc needs it to already exist before either
# of THESE targets' own tsc pass runs, on a checkout where `vite dev`/
# `vite build` has never run yet.
web-typecheck:
	cd web && npm run typecheck

web-lint:
	cd web && npm run lint

# web-check-dto-types (§12.1: "no hand-written response types anywhere")
# enforces that no .ts/.tsx file under web/src redeclares a type/interface
# name contracts/gen/ts/*.ts already generates -- see
# web/scripts/check-no-dto-redeclaration.mjs's own top comment for why this
# specific, name-collision shape was chosen over a field-shape comparison.
web-check-dto-types:
	cd web && npm run check-dto-types

# web-test (§12.1's own data layer, Step 80: "WS transport -> event log ->
# reducer -> query invalidation"): typechecks web/src/**/__tests__ (its own
# standalone tsconfig.vitest.json -- see web/README.md's own "Testing"
# section for why that tree is not part of web-typecheck's own tsc -b
# project) and runs the real pipeline tests (vitest) -- transport.test.ts/
# sessionStream.test.ts drive the real transport/reducer against a real
# local fake WS server, not hand-made objects.
web-test:
	cd web && npm test

# web-build produces the web UI's static bundle, written DIRECTLY into
# internal/adapters/inbound/webui/dist/ (web/vite.config.ts's own outDir --
# see that file's own comment for why go:embed's own directive syntax rules
# out the more conventional web/dist here). Required before
# `go build -tags web_assets ./cmd/control-plane` can compile at all (see
# internal/adapters/inbound/webui's own doc comment) -- the single-binary
# `make dist` recipe that wires the two together end to end is a later
# Step's own scope, not built here.
web-build:
	cd web && npm run build

# web-check is a LOCAL convenience only (typecheck + lint + the DTO-name
# guard + test + build, in the order most likely to fail fast) -- CI
# (.github/workflows/ci.yml's own `web` job) runs the same npm scripts as
# separate steps instead, for per-concern failure attribution in the
# Actions UI rather than one opaque `make` invocation.
web-check: web-typecheck web-lint web-check-dto-types web-test web-build

# dist is the single-binary recipe web-build's own comment and
# assets_embed.go/doc.go (internal/adapters/inbound/webui) both name and
# defer: wiring `make web-build` and `go build -tags web_assets` together
# end to end (§12.1: "one binary + Postgres", §12.4: "make dist produces
# the single self-contained binary"). Depends on web-build so `make dist`
# alone -- from a checkout with only `cd web && npm ci` already run --
# produces a complete binary with no separate step; web-build's own `vite
# build` empties and rewrites its outDir every run (vite.config.ts's
# default emptyOutDir), so this never silently embeds a stale dist/ left
# over from a previous branch or build. Only cmd/control-plane is built:
# cmd/sandbox-agent embeds no web assets and is not the "single self-
# contained binary" §12.4 means -- it stays on plain `go build` outside
# this target, unaffected by the web_assets tag. Output is `narvi` at the
# repo root (IMPLEMENTATION_PLAN.md's own "make dist produces the
# standalone narvi binary"; TECHNICAL_PLAN.md §12.1's "narvi serve" is
# this same binary invoking cmd/control-plane/main.go's own "serve"
# subcommand) -- gitignored the same way /control-plane and
# /sandbox-agent already are. No stripping or version-stamping: no
# build-time version pipeline exists anywhere in this repo yet (see
# internal/sandboxagent/boot/config.go's own defaultAgentVersion comment),
# so inventing one only for this target would be its own, un-asked-for
# scope rather than something §12.4 requires.
# lint-web-assets runs the arch-test over the code the DEFAULT build
# context cannot see. `make lint`'s own narvichecks pass reads only
# untagged files, so a client-side net/http symbol or an os/exec import
# behind //go:build web_assets would ship in the release binary having
# been analyzed by nothing at all -- an arch-test blind to shipped code is
# not an arch-test.
#
# The tag is passed via GOFLAGS, deliberately: `narvichecks -tags X` is
# accepted and SILENTLY IGNORED (the analysis framework's own flag set
# does not define -tags), so that spelling exits 0 having checked
# nothing. A check that cannot fail is worse than no check, because it
# reads as coverage.
#
# Depends on web-build for the same reason `dist` does: the tagged file
# embeds `all:dist` and does not compile until that bundle exists.
lint-web-assets: web-build
	GOFLAGS=-tags=web_assets go run ./tools/lint/narvichecks ./...

dist: web-build lint-web-assets
	go build -tags web_assets -o narvi ./cmd/control-plane

# verify-control-plane-image is Step 162's own exit-criterion proof
# (docs/TECHNICAL_PLAN.md §41.1), run locally and by
# .github/workflows/ci.yml's own "control-plane-image" job on every PR AND
# every v*.*.* tag push (publish-control-plane-image `needs:` that same
# job -- §41.1 review round 1, finding P6 -- so nothing reaches GHCR
# without this target passing against that exact commit first).
#
# Brings up ONLY docker-compose.dev.yml's own postgres service -- never
# its objectstore service (§41.1 review round 1, finding P4, written when
# that service was still MinIO+minio-init): the object-store variables are
# entirely optional, feature-flagged on NARVI_OBJECT_STORE_ENDPOINT alone
# (internal/platform/config.go), and this target's own containers never
# set it, so no running object-store backend is ever needed to boot. This
# was originally ALSO a deliberate sidestep of MinIO's own broken
# anonymous pull (minio-init's image had stopped answering Docker Hub
# pulls) -- that reason no longer applies now that docker-compose.dev.yml's
# objectstore service pulls cleanly (see that file's own comment), but the
# underlying reason to skip it here still holds on its own: this target
# has no reason to bring any object-store backend up at all.
#
# Runs the compose stack under its OWN project name (-p), fully separate
# from `make dev`'s default project: this target must not disturb (or be
# disturbed by) a developer's already-running dev stack, and bringing up
# a SEPARATE, disposable Postgres (own container, own volume, own
# network, torn down in the trap below) is simpler and safer than trying
# to share one — a fresh, guaranteed-freshly-migrated database beats
# reusing whatever schema state a long-lived `make dev` volume happens to
# be in. NARVI_DEV_PG_PORT is overridden to a dedicated port for this
# project alone, so its own host-published port binding can never collide
# with a `make dev` stack that is already up on the default one.
#
# The control-plane container(s) below reach Postgres over that compose
# project's OWN network, by the plain service name "postgres" (compose's
# embedded DNS resolves it, confirmed empirically), NOT via
# host.docker.internal + the published host port the way this target used
# to. That published port is bound to 127.0.0.1 only (docker-compose.dev.
# yml), which host.docker.internal resolves straight to on Docker
# Desktop's own loopback-routing gateway -- but NOT on a plain Linux
# Engine, where host.docker.internal resolves to the docker0 bridge
# gateway, and a 127.0.0.1-bound published port's own docker-proxy/DNAT
# rule never answers traffic arriving from there (§41.1 review round 1,
# finding P4 -- reproduced directly: a container dialing the docker0
# gateway got connection-refused against a port docker-compose.dev.yml
# publishes exactly this way). The compose-network approach sidesteps the
# whole distinction: confirmed working identically against a real Docker
# Desktop instance and Linux Engine's own bridge-network DNS resolution
# path alike, since neither depends on host.docker.internal at all.
#
# This Step's own exit criterion (§41.1) has three parts, checked in
# order below -- each one replacing what an earlier version of this
# target tried to prove with a single `curl` loop, which could not
# actually prove any of them (§41.1 review round 1, findings P1-P3: a
# live probe that only checks "not 404" cannot distinguish a genuinely
# absent route from one behind auth middleware that answers 401 for ANY
# unmatched sub-path — including a REMOVED one — and never notices an
# EXTRA route the golden doesn't have at all):
#
#   1. `docker run <image> routes` (the "routes" subcommand,
#      controlplane/routescmd.go) against a fresh, UNMIGRATED Postgres,
#      piped straight to `cmp` against controlplane/testdata/
#      routes.golden. "routes" is READ-ONLY (§41.1 review round 2, finding
#      Q1/Q3 -- it used to apply migrations before Build, which made a
#      read-only listing forward-migrate whatever database it was pointed
#      at; it no longer does, since Build's router construction does not
#      need a migrated schema at all). It loads config, opens the pool,
#      refuses a Postgres server below the supported floor (the compose
#      file's postgres:17-alpine passes), and calls the EXACT SAME Build
#      serve() calls -- it just never
#      calls GitHub and never starts a listener (no
#      verifyGitHubAppScopeAtBoot, no app.Run) -- so this is a clean,
#      byte-for-byte route-table-identity proof, independent of GitHub
#      reachability AND of the schema's migration state.
#      TestRunRoutesCommand_MatchesGolden
#      (controlplane/routescmd_integration_test.go) pins this same
#      output format in Go; this is that same proof, run against the
#      actual packaged image instead of `go test`.
#   2. The image actually SERVES real HTTP traffic. tools/ghappstub is a
#      tiny local stand-in for GitHub's own REST API (GET /app only),
#      built and run as a plain background process on THIS host (never a
#      new image pull). The control-plane container is pointed at it via
#      NARVI_GITHUB_API_BASE_URL (internal/platform/config.go -- §41.1
#      review round 1 finding P2's own fix for the hard-coded
#      "https://api.github.com" literal that made this proof impossible:
#      serve()'s own real, UNMODIFIED verifyGitHubAppScopeAtBoot check
#      used to refuse to boot against a bogus fixture App ID, and the
#      only alternatives were reaching the real GitHub API from CI or
#      weakening the boot-time check itself, which §30.4(4) forbids).
#      ghappstub grants exactly the read-only permission set that check
#      accepts, so the packaged image's own real scope check runs,
#      succeeds, and /health then answers a genuine 200 -- proving the
#      image opens its listener and serves, not merely that its router
#      object can be constructed. Reached via
#      --add-host=host.docker.internal:host-gateway (this one IS the
#      right tool for reaching a wildcard-bound HOST PROCESS, unlike the
#      Postgres case above -- host-gateway resolves to an address the
#      HOST'S OWN kernel routes to any 0.0.0.0-bound process, on both
#      Docker Desktop and a plain Linux Engine, which is exactly what
#      tools/ghappstub's own doc comment requires of it).
#   3. A second, freshly-run container with ZERO configuration must exit
#      non-zero with platform.Config's own validation message on stderr,
#      never a panic/stack trace -- unchanged from before, and checked
#      FIRST below since it needs neither Postgres nor ghappstub.
#
# --platform linux/amd64 is pinned deliberately, not left to the host's
# own default: .github/workflows/ci.yml's own control-plane-image and
# publish-control-plane-image jobs both build on ubuntu-latest (amd64),
# and deploy/control-plane/deployment.yaml targets an ordinary amd64 cloud
# node pool -- an arm64 host (e.g. Apple Silicon) building without this
# pin gets a DIFFERENT image than the one CI verifies and the one that
# ships. §41.1 review round 1 (finding P7) asked whether this pin is still
# earning its keep, since the control-plane BINARY itself builds cleanly
# for arm64 (`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build
# ./cmd/control-plane` succeeds). It is: `make dist` (what this
# Dockerfile's own build stage runs) depends on lint-web-assets, which
# loads every package under GOFLAGS=-tags=web_assets, INCLUDING _test.go
# files that never ship in the binary -- and
# internal/platform/otel_test.go fails to even compile under
# GOOS=linux/GOARCH=arm64 (undefined: syscall.Dup2, confirmed directly
# against this exact worktree, both as a bare `go vet` and through the
# built narvichecks binary). So a plain `docker build .` with no
# --platform, on a real arm64 host, DOES fail in stage 1 without this pin
# -- a pre-existing, out-of-scope arm64 test bug (unix.Dup2/syscall.Dup3
# would work there instead), left unfixed here and named in this PR's own
# description; the pin stays.
NARVI_CPVERIFY_COMPOSE_PROJECT := narvi-cpverify
NARVI_CPVERIFY_PG_PORT := 25432
NARVI_CPVERIFY_GHAPPSTUB_PORT := 18081

verify-control-plane-image:
	set -eu; \
	GHAPPSTUB_PID=""; \
	trap ' \
		docker rm -f narvi-control-plane-verify >/dev/null 2>&1 || true; \
		if [ -n "$$GHAPPSTUB_PID" ]; then kill "$$GHAPPSTUB_PID" >/dev/null 2>&1 || true; fi; \
		NARVI_DEV_PG_PORT=$(NARVI_CPVERIFY_PG_PORT) docker compose -f docker-compose.dev.yml -p $(NARVI_CPVERIFY_COMPOSE_PROJECT) down -v >/dev/null 2>&1 || true \
	' EXIT; \
	docker build --platform linux/amd64 -t narvi-control-plane:verify .; \
	NARVI_DEV_PG_PORT=$(NARVI_CPVERIFY_PG_PORT) docker compose -f docker-compose.dev.yml -p $(NARVI_CPVERIFY_COMPOSE_PROJECT) up -d --wait postgres; \
	NETWORK=$(NARVI_CPVERIFY_COMPOSE_PROJECT)_default; \
	DBURL=postgres://narvi:narvi@postgres:5432/narvi?sslmode=disable; \
	echo "--- checking unconfigured boot refuses cleanly ---"; \
	set +e; \
	docker run --rm narvi-control-plane:verify serve >/tmp/narvi-control-plane-noconfig.stdout 2>/tmp/narvi-control-plane-noconfig.stderr; \
	status=$$?; \
	set -e; \
	if [ "$$status" -eq 0 ]; then \
		echo "expected non-zero exit with no configuration at all, got 0" >&2; \
		exit 1; \
	fi; \
	if ! grep -qi "missing required" /tmp/narvi-control-plane-noconfig.stderr; then \
		echo "expected platform.Config's own validation message (\"missing required ...\") on stderr" >&2; \
		cat /tmp/narvi-control-plane-noconfig.stderr >&2; \
		exit 1; \
	fi; \
	if grep -qiE 'panic:|goroutine [0-9]+ \[' /tmp/narvi-control-plane-noconfig.stderr; then \
		echo "got a panic/stack trace on stderr, not a clean validation error" >&2; \
		cat /tmp/narvi-control-plane-noconfig.stderr >&2; \
		exit 1; \
	fi; \
	echo "unconfigured boot OK: exit=$$status, stderr names platform.Config's own validation message, no panic"; \
	echo "--- checking the route table (docker run <image> routes) ---"; \
	docker run --rm --network "$$NETWORK" \
		-e NARVI_STAGE=development \
		-e NARVI_DATABASE_URL="$$DBURL" \
		-e NARVI_HMAC_SANDBOX_SECRET=dev-only-insecure-sandbox-secret \
		-e NARVI_HMAC_BOTS_SECRET=dev-only-insecure-bots-secret \
		-e NARVI_HMAC_WEBHOOK_SECRET=dev-only-insecure-webhook-secret \
		-e NARVI_GITHUB_CLIENT_ID=dev-github-client-id-placeholder \
		-e NARVI_GITHUB_CLIENT_SECRET=dev-github-client-secret-placeholder \
		-e NARVI_GITHUB_WEBHOOK_SECRET=dev-only-insecure-github-webhook-secret \
		-e NARVI_GITHUB_BOT_HANDLE=narvi-bot \
		-e NARVI_GITHUB_BOT_TOKEN=dev-github-bot-token-placeholder \
		-e NARVI_PUBLIC_BASE_URL=http://localhost:18080 \
		-e NARVI_TOKEN_ENCRYPTION_KEY=X4x5GAK5D4bwFxg5fEzToXLfPfe2XwZp8U3CR/Pl1Z4= \
		-e NARVI_ALLOWED_GITHUB_ORGS=dev-org-placeholder \
		-e NARVI_MODAL_BASE_URL=http://host.docker.internal:9999 \
		-e NARVI_MODAL_AUTH_TOKEN=dev-modal-token-placeholder \
		-e NARVI_LINEAR_WEBHOOK_SECRET=dev-linear-webhook-secret-placeholder \
		-e NARVI_LINEAR_CLIENT_ID=dev-linear-client-id-placeholder \
		-e NARVI_LINEAR_CLIENT_SECRET=dev-linear-client-secret-placeholder \
		-e NARVI_LINEAR_DEFAULT_REPO_NAME=narvi \
		-e NARVI_LINEAR_DEFAULT_REPO_URL=https://github.com/narvidev/narvi \
		-e NARVI_SLACK_SIGNING_SECRET=dev-slack-signing-secret-placeholder \
		-e NARVI_SLACK_BOT_TOKEN=dev-slack-bot-token-placeholder \
		-e NARVI_ANTHROPIC_API_KEY=dev-anthropic-api-key-placeholder \
		-e NARVI_INTENT_CLASSIFIER_PROVIDER=anthropic \
		-e NARVI_INTENT_CLASSIFIER_MODEL=claude-haiku-4-5 \
		-e NARVI_PI_DEFAULT_MODEL=anthropic/claude-haiku-4-5 \
		-e NARVI_GITHUB_APP_ID=999999 \
		-e NARVI_GITHUB_APP_PRIVATE_KEY=LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQpNSUlFcEFJQkFBS0NBUUVBMlozYVRnSXR6cE1YaXd0UVZGZW16VlZsd0JYY1E1RUJ1UUNnT281SG1tNnpyV25DCjliR0xUSzF4S1I1eFVqLy9Rck9taXJBb25lZlB3QmhnVmloTXpoL1NYMHpPOUgvWWhiS3F5aVVsRHI3ck0vMlYKMDZhVWxFdEtLcEZwbWVDemNSaUtPaGFTeWt1Q09XYVJzQWpWMzFSUGVVTi9MaVl6VUswTmlhL2piU05BRENYQwp3MzJKUjh0TmE1U1VwOFJ6amJkdWdUd0EvT1l4SXZTNmZSTnYvM0lWUXVBSGZaTFhHTmFhZGt3KzBPem1LY2x3Ck9NQmZZejRYRjdzOHFGOWR5eFhscm84eTNZak1COGcxYXJBcG9IeExyVlZ5S0xmN3h6VWJ3cG1uTW9QS2NKanYKMXN4bG5BMFhWcEwrZk1RN3RoV3dkOUZuSDBpOS8vcCs0c0dmeXdJREFRQUJBb0lCQUNIUngyQ0NOQzQ3YTlnLwpETi9lczF5TDNnRkpKRzhYdFFYVVZCSmxsRGtxNVIrWkpTUmIwRU05WFMyL3ZtckM2VityWGNHRitQbjVVYThQCjJzRHBDRzZzUVZ4d0ttV1RETXBTWnZwOVpWSHlWOGsvcXE0MjREWmZzUW9HaVR2UjBQRk5tQVhKQmswTUNSUDAKbmNXV3llNG9ReVdjV01LS1MwVkpiNllyUUpQd01lYVpwbkxEUGsvUDFhZnZyVkxHMG81SXRZNUxGa1dHaVdTYgpDbCtwOERGbytSWlFmVW1ERzdEY2hPWHIvZTJvd1NEODFIV2N3SXlzUlZxcGxPL3d4M2xuMjJIaUR5dVVxWTN4CmNQS2w5RHZ6c0I1NzZVU09MS0IvSGkvTjNIemc1bCt2V1MzZVZYeXovWlZYRnkrY3NkVkV6eG03QjA4QWlZK1UKRmo3Q3hjRUNnWUVBLzVDMkRWazMwQXUzRElYTnpxalFXUWJYV3BsWG5MNFU1NUJsUExYSWt3QlRHVU4rNFlOMQppQUNOM00wMUkyVnRHQ1B4a2pVbTg1WWxMc2tJYitaNGpyeW9NWk5XQzd1dzNyQ01LYit4aCtmZmdpdWNjSnRMClBMWGNsU203NzFBQ2FBT2FOR0R5RkduK3V3UzM5WDZ6MGJvaXIzc1I2NkFkVGx6TzJVYlhDNnNDZ1lFQTJmeWQKemhaYXRaMGxsYnZrcHdTbnozOEd5aWpnQjI1NmNyQ1dBSFo1dmwrVndvZ2Y0ZnllT0tacTFIalZkVSs3cUJOUgpEcGJDYVlkQWEwTXdMdXZ2Ti9jWVROVkpYUlM2S2ZOL3ZLUXBFQVFSMXN4L29Rd2s5TW9lbjJoSFoxVnBzM0pCClYrdVk3cDE0bVYxR2JIdjM1V3hQeXdKR1FWdlZiMklVWnNaK25HRUNnWUVBNVYwNUpxM0YyNkJIL3FNdjNLUEIKcWNUc0RsSEZRZFdPNld5OGowb080Mi9OSk1WZzRJQ2RRUnhPTmJhdVZFQTVNd3MvU1pzT2hGdGlyNlNaUCtTMgptbFJURjN0R0pHMmxCWmVwaythSkxKSThGSldUWjdUWVIzcG9xQzYyanNkZUFZQUtLNncrVjNmeHVHTTV2c2lpCkZqNVoxdWc3WXg5bWJlZjVkU09RNk5VQ2dZQlBWRGx4aUgwV1hzd1F3OElnYmZkTDhlUmNxYWR0ek96TzFDaWkKbm5zTHB1bHZVKzZXWlVLSFJ6alZmZXZndDFXSmd3NGFpdzdSTEtGcTU1YWZYTWsveXJLVE00TnhWbHV4YktYdAoxcWdDNWhnLzNVZ05LY2hCTlZVVG1mVnlTNGtkL3RSODFJWmhQL2xsaHFaY1VIa1VpdWcyN3VyMldoOUFXNmNsCkI5T0h3UUtCZ1FEekt2YzMvWDZ6NzdMeUFqb1BIZUpIbXQyL2tSWllJQjNmUUlsRkg0R3JoVUg1TXdLNklIeUkKWGxPUU53ZHVwdm5QaXlHS0dYeUwvcHJSVGdxQXpGMUFPNW0xWG8wVlJnMVZTeGp6Y1RPTU0zVGpnYU5GYmlMdwpreUovZjlhdzhrUTU2RFA2OWlzV1BKaVUyQko1blZLUTJPVEJwSHNTa2h5eS94amZaT29zbFE9PQotLS0tLUVORCBSU0EgUFJJVkFURSBLRVktLS0tLQo= \
		narvi-control-plane:verify routes > /tmp/narvi-control-plane-routes.actual; \
	if ! cmp -s controlplane/testdata/routes.golden /tmp/narvi-control-plane-routes.actual; then \
		echo "route table does not match controlplane/testdata/routes.golden byte-for-byte:" >&2; \
		diff -u controlplane/testdata/routes.golden /tmp/narvi-control-plane-routes.actual >&2 || true; \
		exit 1; \
	fi; \
	echo "routes OK: docker run <image> routes matches controlplane/testdata/routes.golden byte-for-byte"; \
	echo "--- checking the image actually serves (ghappstub + /health) ---"; \
	go build -o /tmp/narvi-ghappstub ./tools/ghappstub; \
	PORT=$(NARVI_CPVERIFY_GHAPPSTUB_PORT) /tmp/narvi-ghappstub & \
	GHAPPSTUB_PID=$$!; \
	stub_ok=""; \
	for i in $$(seq 1 30); do \
		if curl -fsS "http://127.0.0.1:$(NARVI_CPVERIFY_GHAPPSTUB_PORT)/app" >/dev/null 2>&1; then stub_ok=1; break; fi; \
		sleep 1; \
	done; \
	if [ -z "$$stub_ok" ]; then \
		echo "tools/ghappstub never became ready" >&2; \
		exit 1; \
	fi; \
	docker rm -f narvi-control-plane-verify >/dev/null 2>&1 || true; \
	docker run -d --name narvi-control-plane-verify \
		--network "$$NETWORK" \
		--add-host=host.docker.internal:host-gateway \
		-p 18080:8080 \
		-e NARVI_STAGE=development \
		-e NARVI_DATABASE_URL="$$DBURL" \
		-e NARVI_GITHUB_API_BASE_URL=http://host.docker.internal:$(NARVI_CPVERIFY_GHAPPSTUB_PORT) \
		-e NARVI_HMAC_SANDBOX_SECRET=dev-only-insecure-sandbox-secret \
		-e NARVI_HMAC_BOTS_SECRET=dev-only-insecure-bots-secret \
		-e NARVI_HMAC_WEBHOOK_SECRET=dev-only-insecure-webhook-secret \
		-e NARVI_GITHUB_CLIENT_ID=dev-github-client-id-placeholder \
		-e NARVI_GITHUB_CLIENT_SECRET=dev-github-client-secret-placeholder \
		-e NARVI_GITHUB_WEBHOOK_SECRET=dev-only-insecure-github-webhook-secret \
		-e NARVI_GITHUB_BOT_HANDLE=narvi-bot \
		-e NARVI_GITHUB_BOT_TOKEN=dev-github-bot-token-placeholder \
		-e NARVI_PUBLIC_BASE_URL=http://localhost:18080 \
		-e NARVI_TOKEN_ENCRYPTION_KEY=X4x5GAK5D4bwFxg5fEzToXLfPfe2XwZp8U3CR/Pl1Z4= \
		-e NARVI_ALLOWED_GITHUB_ORGS=dev-org-placeholder \
		-e NARVI_MODAL_BASE_URL=http://host.docker.internal:9999 \
		-e NARVI_MODAL_AUTH_TOKEN=dev-modal-token-placeholder \
		-e NARVI_LINEAR_WEBHOOK_SECRET=dev-linear-webhook-secret-placeholder \
		-e NARVI_LINEAR_CLIENT_ID=dev-linear-client-id-placeholder \
		-e NARVI_LINEAR_CLIENT_SECRET=dev-linear-client-secret-placeholder \
		-e NARVI_LINEAR_DEFAULT_REPO_NAME=narvi \
		-e NARVI_LINEAR_DEFAULT_REPO_URL=https://github.com/narvidev/narvi \
		-e NARVI_SLACK_SIGNING_SECRET=dev-slack-signing-secret-placeholder \
		-e NARVI_SLACK_BOT_TOKEN=dev-slack-bot-token-placeholder \
		-e NARVI_ANTHROPIC_API_KEY=dev-anthropic-api-key-placeholder \
		-e NARVI_INTENT_CLASSIFIER_PROVIDER=anthropic \
		-e NARVI_INTENT_CLASSIFIER_MODEL=claude-haiku-4-5 \
		-e NARVI_PI_DEFAULT_MODEL=anthropic/claude-haiku-4-5 \
		-e NARVI_GITHUB_APP_ID=999999 \
		-e NARVI_GITHUB_APP_PRIVATE_KEY=LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQpNSUlFcEFJQkFBS0NBUUVBMlozYVRnSXR6cE1YaXd0UVZGZW16VlZsd0JYY1E1RUJ1UUNnT281SG1tNnpyV25DCjliR0xUSzF4S1I1eFVqLy9Rck9taXJBb25lZlB3QmhnVmloTXpoL1NYMHpPOUgvWWhiS3F5aVVsRHI3ck0vMlYKMDZhVWxFdEtLcEZwbWVDemNSaUtPaGFTeWt1Q09XYVJzQWpWMzFSUGVVTi9MaVl6VUswTmlhL2piU05BRENYQwp3MzJKUjh0TmE1U1VwOFJ6amJkdWdUd0EvT1l4SXZTNmZSTnYvM0lWUXVBSGZaTFhHTmFhZGt3KzBPem1LY2x3Ck9NQmZZejRYRjdzOHFGOWR5eFhscm84eTNZak1COGcxYXJBcG9IeExyVlZ5S0xmN3h6VWJ3cG1uTW9QS2NKanYKMXN4bG5BMFhWcEwrZk1RN3RoV3dkOUZuSDBpOS8vcCs0c0dmeXdJREFRQUJBb0lCQUNIUngyQ0NOQzQ3YTlnLwpETi9lczF5TDNnRkpKRzhYdFFYVVZCSmxsRGtxNVIrWkpTUmIwRU05WFMyL3ZtckM2VityWGNHRitQbjVVYThQCjJzRHBDRzZzUVZ4d0ttV1RETXBTWnZwOVpWSHlWOGsvcXE0MjREWmZzUW9HaVR2UjBQRk5tQVhKQmswTUNSUDAKbmNXV3llNG9ReVdjV01LS1MwVkpiNllyUUpQd01lYVpwbkxEUGsvUDFhZnZyVkxHMG81SXRZNUxGa1dHaVdTYgpDbCtwOERGbytSWlFmVW1ERzdEY2hPWHIvZTJvd1NEODFIV2N3SXlzUlZxcGxPL3d4M2xuMjJIaUR5dVVxWTN4CmNQS2w5RHZ6c0I1NzZVU09MS0IvSGkvTjNIemc1bCt2V1MzZVZYeXovWlZYRnkrY3NkVkV6eG03QjA4QWlZK1UKRmo3Q3hjRUNnWUVBLzVDMkRWazMwQXUzRElYTnpxalFXUWJYV3BsWG5MNFU1NUJsUExYSWt3QlRHVU4rNFlOMQppQUNOM00wMUkyVnRHQ1B4a2pVbTg1WWxMc2tJYitaNGpyeW9NWk5XQzd1dzNyQ01LYit4aCtmZmdpdWNjSnRMClBMWGNsU203NzFBQ2FBT2FOR0R5RkduK3V3UzM5WDZ6MGJvaXIzc1I2NkFkVGx6TzJVYlhDNnNDZ1lFQTJmeWQKemhaYXRaMGxsYnZrcHdTbnozOEd5aWpnQjI1NmNyQ1dBSFo1dmwrVndvZ2Y0ZnllT0tacTFIalZkVSs3cUJOUgpEcGJDYVlkQWEwTXdMdXZ2Ti9jWVROVkpYUlM2S2ZOL3ZLUXBFQVFSMXN4L29Rd2s5TW9lbjJoSFoxVnBzM0pCClYrdVk3cDE0bVYxR2JIdjM1V3hQeXdKR1FWdlZiMklVWnNaK25HRUNnWUVBNVYwNUpxM0YyNkJIL3FNdjNLUEIKcWNUc0RsSEZRZFdPNld5OGowb080Mi9OSk1WZzRJQ2RRUnhPTmJhdVZFQTVNd3MvU1pzT2hGdGlyNlNaUCtTMgptbFJURjN0R0pHMmxCWmVwaythSkxKSThGSldUWjdUWVIzcG9xQzYyanNkZUFZQUtLNncrVjNmeHVHTTV2c2lpCkZqNVoxdWc3WXg5bWJlZjVkU09RNk5VQ2dZQlBWRGx4aUgwV1hzd1F3OElnYmZkTDhlUmNxYWR0ek96TzFDaWkKbm5zTHB1bHZVKzZXWlVLSFJ6alZmZXZndDFXSmd3NGFpdzdSTEtGcTU1YWZYTWsveXJLVE00TnhWbHV4YktYdAoxcWdDNWhnLzNVZ05LY2hCTlZVVG1mVnlTNGtkL3RSODFJWmhQL2xsaHFaY1VIa1VpdWcyN3VyMldoOUFXNmNsCkI5T0h3UUtCZ1FEekt2YzMvWDZ6NzdMeUFqb1BIZUpIbXQyL2tSWllJQjNmUUlsRkg0R3JoVUg1TXdLNklIeUkKWGxPUU53ZHVwdm5QaXlHS0dYeUwvcHJSVGdxQXpGMUFPNW0xWG8wVlJnMVZTeGp6Y1RPTU0zVGpnYU5GYmlMdwpreUovZjlhdzhrUTU2RFA2OWlzV1BKaVUyQko1blZLUTJPVEJwSHNTa2h5eS94amZaT29zbFE9PQotLS0tLUVORCBSU0EgUFJJVkFURSBLRVktLS0tLQo= \
		narvi-control-plane:verify serve; \
	echo "waiting for /health..."; \
	ok=""; \
	for i in $$(seq 1 60); do \
		if curl -fsS http://localhost:18080/health >/dev/null 2>&1; then ok=1; break; fi; \
		sleep 1; \
	done; \
	if [ -z "$$ok" ]; then \
		echo "control-plane container never became healthy" >&2; \
		docker logs narvi-control-plane-verify >&2 || true; \
		exit 1; \
	fi; \
	echo "serve OK: /health returned 200 (the image's own real, unmodified GitHub App scope check passed against tools/ghappstub)"; \
	echo "verify-control-plane-image: PASS"
