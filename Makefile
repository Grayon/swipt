SHELL := /bin/bash -o pipefail
.SILENT:

RUNTIME := internal/automation/runtime
RUNTIME_BUNDLE := build/runtime/main.jsbundle
RUNTIME_BUNDLE_ANDROID := build/runtime/android/main.jsbundle
RUNTIME_BUNDLE_INPUTS := $(shell find $(RUNTIME)/src $(RUNTIME)/patches -type f) $(addprefix $(RUNTIME)/,package.json app.json babel.config.js metro.config.js metro.transformer.js slots.mjs) package.json bun.lock
HERMESC := node_modules/hermes-compiler/hermesc/$(if $(filter Linux,$(shell uname -s)),linux64-bin,osx-bin)/hermesc

lib: runtime
	go run ./internal/cmd/build_libswipt

lib_android: runtime
	go run ./internal/cmd/build_libswipt -target android

build_android: lib_android runtime_bundle_android
	cd android && ./gradlew :app:assembleDebug --console=plain -q

build_android_apk: lib_android archive_android

archive_android: runtime_bundle_android
	rm -f build/Swipt.apk
	cd android && ./gradlew :app:assembleRelease --console=plain -q $(GRADLE_FLAGS)
	mkdir -p build
	cp android/app/build/outputs/apk/release/Swipt-release.apk build/Swipt.apk

strings_android:
	go run ./internal/cmd/build_android_strings

material_icons:
	go run ./internal/cmd/build_material_icons

.PHONY: driver drivers
driver:
	go run ./internal/cmd/build_driver

drivers:
	go run ./internal/cmd/build_driver -target all

runtime:
	bun install --frozen-lockfile
	cd $(RUNTIME) && bun build.mjs

encodings:
	cd $(RUNTIME) && bun encodings.mjs

proto:
	node_modules/.bin/buf generate
	node_modules/.bin/buf generate internal/android --template internal/android/buf.gen.yaml

$(RUNTIME_BUNDLE): $(RUNTIME_BUNDLE_INPUTS)
	mkdir -p build/runtime
	cd $(RUNTIME) && CI=1 bun expo export:embed --platform ios --dev false --minify false --entry-file src/app/index.tsx --bundle-output ../../../build/runtime/main.js --assets-dest ../../../build/runtime/assets
	$(HERMESC) -emit-binary -O -w -out $@ build/runtime/main.js

runtime_bundle: $(RUNTIME_BUNDLE)

$(RUNTIME_BUNDLE_ANDROID): $(RUNTIME_BUNDLE_INPUTS)
	mkdir -p build/runtime/android
	cd $(RUNTIME) && CI=1 bun expo export:embed --platform android --dev false --minify false --entry-file src/app/index.tsx --bundle-output ../../../build/runtime/main.android.js --assets-dest ../../../build/runtime/android-res
	$(HERMESC) -emit-binary -O -w -out $@ build/runtime/main.android.js

runtime_bundle_android: $(RUNTIME_BUNDLE_ANDROID)

build_ios: runtime_bundle
	xcodebuild build -skipMacroValidation -derivedDataPath build/DerivedData $(XCODEBUILD_FLAGS) -scheme Swipt -configuration Debug -destination 'generic/platform=iOS' | xcbeautify | grep -A 10 -e "Build Succeeded" -e "BUILD FAILED" -e "❌"

build_macos:
	xcodebuild build -skipMacroValidation -derivedDataPath build/DerivedData $(XCODEBUILD_FLAGS) -scheme 'Swipt macOS' -configuration Debug -destination 'generic/platform=macOS' | xcbeautify | grep -A 10 -e "Build Succeeded" -e "BUILD FAILED" -e "❌"

build_ios_ipa: lib
	bun dev frameworks
	$(MAKE) archive_ios_ipa

archive_ios_ipa: runtime_bundle
	rm -rf build/Swipt-iOS.xcarchive build/Payload build/Swipt.ipa build/Swipt-iphoneos-arm64.deb build/Swipt-iphoneos-arm64e.deb build/metadata.json
	xcodebuild archive -skipMacroValidation -derivedDataPath build/DerivedData $(XCODEBUILD_FLAGS) -scheme Swipt -configuration Release -destination 'generic/platform=iOS' -archivePath build/Swipt-iOS.xcarchive \
		CODE_SIGNING_ALLOWED=NO | xcbeautify
	mkdir build/Payload
	cp -R build/Swipt-iOS.xcarchive/Products/Applications/Swipt.app build/Payload/
	rm -rf build/Payload/Swipt.app/Frameworks/*.framework/{Headers,PrivateHeaders,Modules}
	cd build && { \
		find Payload/Swipt.app/DeveloperDiskImage -mindepth 1 | LC_ALL=C sort; \
		find Payload/Swipt.app/Frameworks -mindepth 1 ! -path 'Payload/Swipt.app/Frameworks/LibSwipt.framework*' | LC_ALL=C sort; \
		find Payload/Swipt.app/Assets.car Payload/Swipt.app/Frameworks/LibSwipt.framework -mindepth 0 2>/dev/null | LC_ALL=C sort; \
		find Payload ! -path 'Payload/Swipt.app/DeveloperDiskImage*' ! -path 'Payload/Swipt.app/Frameworks*' ! -path 'Payload/Swipt.app/Assets.car' | LC_ALL=C sort; \
	} | zip -qy Swipt.ipa -@
	go run ./internal/cmd/build_deb
	rm -rf build/Payload

altstore_icon:
	rm -rf build/altstore
	mkdir -p build/altstore
	"$$(xcode-select -p)/../Applications/Icon Composer.app/Contents/Executables/ictool" Swipt/Resources/AppIcon.icon \
		--export-image --output-file build/altstore/icon.png --platform iOS --rendition Default --width 568 --height 568 --scale 1 > /dev/null
	# AltStore draws icons on a white background, clipped to a circle or a height/5 corner radius
	# (AltStore fafd76e, AltStore/Components/AppIconImageView.swift:46-65), so the transparent
	# corners and edge highlight of the exported squircle show up as a white border.
	sips --cropToHeightWidth 512 512 build/altstore/icon.png > /dev/null

altstore_source: altstore_icon
	go run ./internal/cmd/build_altstore_source

fmt:
	golangci-lint fmt
	bun fmt
	go run ./internal/cmd/format_xcstrings $$(find Swipt -name '*.xcstrings') android/app/Localizable.xcstrings
	cd android && ./gradlew :app:spotlessApply --console=plain -q

lint:
	golangci-lint run ./...
	go run ./internal/cmd/with_toolchain -target linux-arm64,win32-arm64,android-arm64 golangci-lint run ./...
	! grep -n 'localizedDescription' internal/graphics/*.m | grep -v '^internal/graphics/error_darwin.m'
	! grep -nE '[eE]rror:nil' internal/graphics/*.m | grep -vE 'removeItemAtURL|regularExpressionWithPattern|NSJSONSerialization'

lint_install:
	GOTOOLCHAIN=go1.27.1+auto go install -v github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
