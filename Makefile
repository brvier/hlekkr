# Hlekkr — build and test entry points. See CLAUDE.md.

GO        ?= go
SEEDS     ?= 1000
FUZZTIME  ?= 20s
ANDROID_HOME     ?= $(HOME)/Android/Sdk
ANDROID_NDK_HOME ?= $(ANDROID_HOME)/ndk/28.2.13676358
JAVA_HOME_GRADLE ?= /opt/android-studio/jbr
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X hlekkr/core/brand.Version=$(VERSION)
PKGVER    ?= $(shell sed -n 's/^pkgver=//p' packaging/arch/PKGBUILD)
MACOS_MIN ?= 13.0

.PHONY: check vet test race build build-arm64 build-macos proto notices icon sim e2e e2e-smoke e2e-big fuzz shell-test dist android-aar android-apk android-release android-test desktop desktop-test site site-card clean

check: vet test shell-test

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

race:
	# -p=2 keeps the full race run within the CI and local time budgets.
	$(GO) test -race -p=2 ./... -count=1

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

build-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/linux-arm64/ ./cmd/...

# macOS, to run on a Mac (the CI's): bin/macos/, one binary for both
# processors, signed by nobody ("-") as Apple's processors require. cgo is
# needed there, for the file change notification (D57); the oldest macOS
# served is the one of Go itself.
build-macos:
	for arch in arm64 amd64; do \
		CGO_ENABLED=1 GOOS=darwin GOARCH=$$arch MACOSX_DEPLOYMENT_TARGET=$(MACOS_MIN) \
			$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/macos-$$arch/ ./cmd/... || exit 1; \
	done
	mkdir -p bin/macos
	for b in hlekkrd hlekkrctl; do \
		lipo -create -output bin/macos/$$b bin/macos-arm64/$$b bin/macos-amd64/$$b && \
			codesign --force --sign - bin/macos/$$b || exit 1; \
	done

proto:
	PATH="$$(dirname $$($(GO) tool -n protoc-gen-go)):$$PATH" protoc --go_out=. --go_opt=paths=source_relative core/protocol/pb/*.proto

# Licenses of the Go modules in the binaries (docs/DECISIONS.md D15);
# internal/notices checks that NOTICES is up to date.
notices:
	$(GO) run ./internal/notices -o NOTICES

# App icon (D48): docs/img/icone.svg, logo.svg and the Android adaptive icon layers,
# and the website's stone and runes (pierre.svg, runes.svg).
icon:
	python3 docs/img/icon.py

# Panel model, the desktop application's requests and the website (node's
# built-in test runner).
shell-test:
	@if command -v node >/dev/null; then node --test shell/tests/*.test.js desktop/tests/*.test.js site/tests/*.test.js; else echo "node absent: panel tests skipped"; fi

# Source archive for packaging/arch/PKGBUILD: the tracked and new files of
# the working tree (not ignored ones).
dist:
	mkdir -p dist
	git ls-files -co --exclude-standard | grep -v '^dist/' | \
		tar czf dist/hlekkr-$(PKGVER).tar.gz --transform 's,^,hlekkr-$(PKGVER)/,' -T -

sim:
	$(GO) test ./sim/ -run TestSimulation -count=1 -timeout 60m -args -seeds=$(SEEDS)

# End-to-end acceptance tests with two real daemons (SPEC.md §12).
e2e:
	HLEKKR_E2E=1 $(GO) test ./test/e2e -count=1 -v -timeout 30m

# A short acceptance smoke for every pull request. The complete matrix stays
# in e2e.yml, on demand and weekly, rather than running it on every push.
e2e-smoke:
	HLEKKR_E2E=1 $(GO) test ./test/e2e -run '^(TestRefusals|TestUntrustedNodeAcceptance)$$' -count=1 -v -timeout 5m

# Same with a 2 GiB file; data goes to ~/.cache (not the tmpfs /tmp).
e2e-big:
	HLEKKR_E2E=1 HLEKKR_E2E_BIG=1 HLEKKR_E2E_DIR=$(HOME)/.cache $(GO) test ./test/e2e -count=1 -v -timeout 90m

fuzz:
	@$(GO) list -f '{{.ImportPath}}' ./... | while read pkg; do \
		for f in $$($(GO) test -list 'Fuzz.*' $$pkg | grep '^Fuzz'); do \
			echo "== $$pkg $$f"; \
			$(GO) test $$pkg -run '^$$' -fuzz "^$$f$$" -fuzztime $(FUZZTIME) || exit 1; \
		done; \
	done

# The folder of the AAR is not in a fresh clone: git keeps no empty folder.
android-aar:
	mkdir -p android/app/libs
	ANDROID_HOME=$(ANDROID_HOME) ANDROID_NDK_HOME=$(ANDROID_NDK_HOME) \
		gomobile bind -target=android/arm64,android/amd64 -androidapi 30 -javapkg fr.rvier.hlekkr.core \
		-ldflags '$(LDFLAGS)' -o android/app/libs/hlekkr.aar ./mobile

android-apk: android-aar
	cd android && JAVA_HOME=$(JAVA_HOME_GRADLE) ANDROID_HOME=$(ANDROID_HOME) ./gradlew assembleDebug --console=plain

# The release APK without a signature, as F-Droid builds it before signing
# it (D59): android/app/build/outputs/apk/release/app-release-unsigned.apk.
android-release: android-aar
	cd android && JAVA_HOME=$(JAVA_HOME_GRADLE) ANDROID_HOME=$(ANDROID_HOME) ./gradlew assembleRelease --console=plain

# Host-side Android tests. Device/emulator acceptance remains a separate
# manual campaign; this target still compiles the Android variant and runs
# whatever unit tests the Gradle project provides.
android-test: android-aar
	cd android && JAVA_HOME=$(JAVA_HOME_GRADLE) ANDROID_HOME=$(ANDROID_HOME) ./gradlew testDebugUnitTest --console=plain

# Desktop application (Qt 6, qmake): desktop/build/, then its tests, which
# need no display.
desktop:
	VERSION=$(VERSION) desktop/bin/build

desktop-test:
	desktop/bin/test

# Website (D56): one page per language, into site/dist. site-card draws
# again the picture shown when a link to the site is shared (needs Chromium).
site:
	node site/build.js

site-card:
	node site/card.js

clean:
	rm -rf bin android/app/build android/app/libs/hlekkr.aar desktop/build site/dist
