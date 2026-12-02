# readais build and test tasks. Run `make help` to list them.

REC_DIR := testdata/recordings

# Sample recordings come from https://github.com/tpainter/pyAIS, pinned to a
# commit so the tests always see the same bytes. They are fetched on demand
# and never committed here.
REC_URL := https://raw.githubusercontent.com/tpainter/pyAIS/a5f7d50324f0b9c90df2611590db863fda35ffcd/recordings

# Each entry is <local name>=<upstream name>. Local names follow
# <name>.<channels>.<encoding>:
#   channels  a | b   mono, AIS channel A (161.975 MHz) or B (162.025 MHz)
#             xx      stereo, two receivers, channels not known
#             x       mono, channel not known
#   encoding  s16le-48k.raw   headerless signed 16-bit, 48 kHz
#             wav             self-describing
# All of them are FM discriminator audio, not IQ.
RECORDINGS := \
	helsinki.xx.s16le-48k.raw=helsinki-210-messages.raw \
	long-beach.x.wav=long-beach-160-messages.wav \
	la-lb.x.wav=_LA_LB_Snippet16_Proc.wav \
	rtlfm-2015-04-19-p45.a.s16le-48k.raw=2015-04-19-test-161975000-p45-s48k.raw \
	rtlfm-2015-04-19-p45.b.s16le-48k.raw=2015-04-19-test-162025000-p45-s48k.raw \
	rtlfm-2015-04-19-p50.a.s16le-48k.raw=2015-04-19-test-161975000-p50-s48k.raw \
	rtlfm-2015-04-19-p50.b.s16le-48k.raw=2015-04-19-test-162025000-p50-s48k.raw \
	rtlfm-2018-07-15-take1.a.s16le-48k.raw=2018-07-15-test-161975000-p51-g30-s48k.raw \
	rtlfm-2018-07-15-take2.a.s16le-48k.raw=2018-07-15-test-161975001-p51-g30-s48k.raw

# The version lives in cmd/readais/version.go. Builds are also stamped with
# what `git describe` says, so that one made between releases shows how far
# past the last tag it is.
BUILD ?= $(shell git describe --tags --always --dirty 2>/dev/null)
GOFLAGS_BUILD := -trimpath -ldflags "-X main.build=$(BUILD)"

PREFIX ?= /usr/local

.DEFAULT_GOAL := build

.PHONY: help build build-pure install test test-recordings recordings clean clean-recordings bump

help: ## List the available tasks
	@awk -F ':.*## ' '/^[a-z-]+:.*## / {printf "%-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the readais binary
	go build $(GOFLAGS_BUILD) -o readais ./cmd/readais

build-pure: ## Build without librtlsdr: no C compiler needed, but no direct RTL-SDR access
	CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -o readais ./cmd/readais

install: ## Install the binary built by `make build` under PREFIX (default /usr/local)
	install -d "$(DESTDIR)$(PREFIX)/bin"
	install -m 755 readais "$(DESTDIR)$(PREFIX)/bin/readais"

test: ## Run the fast tests (recording tests skip themselves if nothing is fetched)
	go test ./...

test-recordings: recordings ## Fetch the sample recordings, then run the tests that decode them
	go test ./internal/demod -run TestRecordings -v

recordings: ## Download the sample recordings (about 150 MB) under normalized names
	@mkdir -p "$(REC_DIR)"
	@set -eu; for entry in $(RECORDINGS); do \
		name=$${entry%%=*}; upstream=$${entry#*=}; \
		dest="$(REC_DIR)/$$name"; \
		[ -s "$$dest" ] && continue; \
		echo "fetching $$name"; \
		curl -sSfL -o "$$dest.part" "$(REC_URL)/$$upstream"; \
		mv "$$dest.part" "$$dest"; \
	done

clean: ## Delete the built binary (the recordings stay; see clean-recordings)
	rm -f readais

clean-recordings: ## Delete the downloaded recordings
	rm -rf "$(REC_DIR)"

# PART is which number `make bump` raises: micro (the default), minor or
# major. TO sets the new version outright instead, as in TO=1.0.0.
PART ?= micro
TO ?=

bump: ## Make a release: raise the version (PART=micro|minor|major, or TO=x.y.z), update the changelog, commit and tag
	@scripts/bump $(if $(TO),$(TO),$(PART))
