# NanoKVM Go / Rigel: one-command firmware build on Ubuntu 22.04 amd64.
# Requires sudo, internet access, working binfmt and loop devices.
SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
.ONESHELL:
.NOTPARALLEL:
.DEFAULT_GOAL := all

ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
WORK ?= $(ROOT)/.firmware-build
SDK := $(WORK)/sdk
OUT ?= $(ROOT)/dist/firmware
SDK_URL ?= https://github.com/sipeed/maix_ax620e_sdk.git
SDK_REF ?= d781b0bc65f268080a18cdb957aa8df8ca5ae86d
PROJECT := AX620Q_emmc_arm32_k419_sipeed_nanoagent
KERNEL := $(SDK)/kernel/linux/linux-4.19.125
DEFCONFIG := $(KERNEL)/arch/arm/configs/axera_$(PROJECT)_defconfig
KCONFIG := $(SDK)/build/out/$(PROJECT)/objs/kernel/linux/linux-4.19.125/.config
BASE_DIR := $(SDK)/rootfs/arm/glibc/debian
BASE_TAR := $(BASE_DIR)/debian_rootfs_base.tar.gz
PRISTINE := $(WORK)/debian-rootfs-with-v4l.tar.gz
SDK_GCC := gcc-arm-10.3-2021.07-x86_64-arm-none-linux-gnueabihf
SDK_BIN := $(WORK)/$(SDK_GCC)/bin
GO_VERSION ?= 1.26.5
NODE_VERSION ?= 22.17.0
PNPM_VERSION ?= 11.3.0
APP_BIN := $(ROOT)/support/toolchains/armv7-toolchain/bin
APP_PATH := $(WORK)/venv/bin:$(WORK)/node-v$(NODE_VERSION)-linux-x64/bin:$(WORK)/go/bin:$(APP_BIN)
JOBS ?= $(shell nproc)
VERSION ?=
DEBIAN_MIRROR ?= https://deb.debian.org/debian
SIGNING_KEY ?=
UVC_CONFIG := USB MEDIA_SUPPORT MEDIA_CAMERA_SUPPORT VIDEO_DEV VIDEO_V4L2 MEDIA_USB_SUPPORT USB_VIDEO_CLASS

.PHONY: all help deps sdk toolchains app kernel-config rootfs image verify
all: image

help:
	@printf '%s\n' 'make = install dependencies, build Rigel app, enable UVC, integrate app into firmware, produce recovery/SD/AXP images' 'Ubuntu 22.04 amd64 VM or physical host with sudo and loop devices' 'Overrides: JOBS=1 SDK_REF=<commit> VERSION=x.y.z SIGNING_KEY=/path/to/key DEBIAN_MIRROR=<url>' 'Output: dist/firmware/ (no flashing performed)' 'make app = app packages only'

deps:
	@test "$$(uname -m)" = x86_64 || { echo "An amd64 Linux build host is required"; exit 1; }
	test "$$(uname -s)" = Linux
	sudo -v
	sudo apt-get update
	sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y build-essential git make gcc g++ bc bison flex libssl-dev libncurses-dev libncurses5-dev libncursesw5-dev u-boot-tools device-tree-compiler texinfo texlive gawk binfmt-support fusefat debootstrap libpcre3 patchelf python3 python3-pip python3-venv python3-lxml python3-pyelftools parted dosfstools mtools e2fsprogs rsync util-linux wget curl xz-utils cmake dpkg-dev debhelper qemu-user-static ca-certificates pkg-config zstd file xxd cpio unzip lzop openssl libelf-dev
	if ! mountpoint -q /proc/sys/fs/binfmt_misc; then sudo mount -t binfmt_misc binfmt_misc /proc/sys/fs/binfmt_misc; fi
	sudo update-binfmts --enable qemu-arm || { sudo update-binfmts --import qemu-arm; sudo update-binfmts --enable qemu-arm; }
	grep -q '^enabled' /proc/sys/fs/binfmt_misc/qemu-arm
	test -x /usr/bin/qemu-arm-static

sdk: deps
	@mkdir -p "$(WORK)"
	if [[ ! -d "$(SDK)/.git" ]]; then git clone "$(SDK_URL)" "$(SDK)"; fi
	if [[ -n "$(SDK_REF)" ]]; then git -C "$(SDK)" fetch origin "$(SDK_REF)"; git -C "$(SDK)" checkout --detach FETCH_HEAD; fi
	git -C "$(SDK)" config -f .gitmodules submodule.msp.url https://github.com/sipeed/maix_ax620e_sdk_msp.git
	git -C "$(SDK)" config -f .gitmodules submodule.kernel.url https://github.com/sipeed/maix_ax620e_sdk_kernel.git
	git -C "$(SDK)" submodule sync --recursive
	git -C "$(SDK)" -c url.https://github.com/.insteadOf=git@github.com: submodule update --init --recursive
	git -C "$(SDK)" rev-parse HEAD

toolchains: deps
	@mkdir -p "$(WORK)"
	if [[ ! -x "$(SDK_BIN)/arm-none-linux-gnueabihf-gcc" ]]; then
	  curl -fL --retry 3 "https://armkeil.blob.core.windows.net/developer/Files/downloads/gnu-a/10.3-2021.07/binrel/$(SDK_GCC).tar.xz" -o "$(WORK)/sdk-gcc.tar.xz"
	  tar -xJf "$(WORK)/sdk-gcc.tar.xz" -C "$(WORK)"
	fi
	if [[ ! -x "$(WORK)/go/bin/go" ]] || [[ "$$("$(WORK)/go/bin/go" version)" != *"go$(GO_VERSION) "* ]]; then
	  curl -fL --retry 3 "https://go.dev/dl/go$(GO_VERSION).linux-amd64.tar.gz" -o "$(WORK)/go.tar.gz"
	  rm -rf "$(WORK)/go"
	  tar -xzf "$(WORK)/go.tar.gz" -C "$(WORK)"
	fi
	if [[ ! -x "$(WORK)/node-v$(NODE_VERSION)-linux-x64/bin/node" ]]; then
	  curl -fL --retry 3 "https://nodejs.org/dist/v$(NODE_VERSION)/node-v$(NODE_VERSION)-linux-x64.tar.xz" -o "$(WORK)/node.tar.xz"
	  tar -xJf "$(WORK)/node.tar.xz" -C "$(WORK)"
	fi
	python3 -m venv "$(WORK)/venv"
	export PATH="$(APP_PATH):$$PATH"
	python -m pip install 'conan==2.30.0' 'cmake==3.31.6' cryptography
	npm install --global --prefix "$(WORK)/node-v$(NODE_VERSION)-linux-x64" "pnpm@$(PNPM_VERSION)"
	cd "$(ROOT)"
	git -c url.https://github.com/.insteadOf=git@github.com: submodule update --init --recursive
	if [[ ! -x "$(APP_BIN)/arm-none-linux-gnueabihf-gcc" ]]; then bash support/scripts/toolchain_setup.sh; fi
	"$(SDK_BIN)/arm-none-linux-gnueabihf-gcc" --version
	"$(APP_BIN)/arm-none-linux-gnueabihf-gcc" --version

app: toolchains
	@cd "$(ROOT)"
	export PATH="$(APP_PATH):$$PATH"
	version="$(VERSION)"
	if [[ -z "$$version" ]]; then
	  version="$$(dpkg-parsechangelog -l debhelper/packages/nanokvm-go/debian/changelog -S Version)"
	fi
	(cd web && pnpm install --frozen-lockfile)
	args=()
	if [[ -n "$(SIGNING_KEY)" ]]; then args+=(--signing-key "$(SIGNING_KEY)"); fi
	python3 build.py release --version "$$version" "$${args[@]}"
	mkdir -p "$(OUT)"
	cp "build/kvmcomm_$${version}_armhf.deb" "build/nanokvm-go_$${version}_armhf.deb" "$(OUT)/"
	cp "build/update/nanokvm-go_$$version.tar.gz" build/update/latest.json "$(OUT)/"
	printf '%s\n' "$$version" > "$(WORK)/app-version"

kernel-config: sdk
	@test -f "$(DEFCONFIG)"
	for symbol in $(UVC_CONFIG); do
	  "$(KERNEL)/scripts/config" --file "$(DEFCONFIG)" --enable "$$symbol"
	  grep -qx "CONFIG_$$symbol=y" "$(DEFCONFIG)"
	done
	# Keep the existing AXera dual-role USB and gadget configuration intact.

rootfs: sdk app
	@cd "$(BASE_DIR)"
	# Cache the unmodified-by-app Debian base, with V4L2 diagnostics installed.
	if [[ ! -f "$(PRISTINE)" ]]; then
	  if [[ -f "$(BASE_TAR)" ]]; then rm -f "$(BASE_TAR)"; fi
	  grep -q 'v4l-utils' mk_debian_base.sh || sed -i 's/evtest usbutils binutils/evtest usbutils v4l-utils binutils/' mk_debian_base.sh
	  grep -q 'v4l-utils' mk_debian_base.sh
	  # Resolve the vendor's hardcoded Tailscale URL if that version vanished.
	  pinned="$$(grep -oE 'https://pkgs.tailscale.com/stable/debian/pool/tailscale_[^ ]+_armhf\.deb' mk_debian_base.sh | head -n1)"
	  if ! curl -fsIL --retry 2 "$$pinned" >/dev/null; then
	    candidate="$$(curl -fsSL --retry 3 https://pkgs.tailscale.com/stable/debian/dists/trixie/main/binary-armhf/Packages | awk '/^Filename: pool\/tailscale_.*_armhf\.deb$$/ {print $$2}' | sort -V | tail -n1)"
	    [[ "$$candidate" == pool/tailscale_*_armhf.deb ]]
	    sed -i "s|$$pinned|https://pkgs.tailscale.com/stable/debian/$$candidate|" mk_debian_base.sh
	  fi
	  sudo -E env TARGET_ARCH=armhf DEBIAN_RELEASE=trixie DEBIAN_MIRROR="$(DEBIAN_MIRROR)" bash ./mk_debian_base.sh .
	  cp "$(BASE_TAR)" "$(PRISTINE)"
	fi
	stage="$$(mktemp -d "$(WORK)/rootfs.XXXXXX")"
	trap 'sudo rm -rf "$$stage"' EXIT
	sudo tar -xzpf "$(PRISTINE)" -C "$$stage"
	sudo install -m755 /usr/bin/qemu-arm-static "$$stage/usr/bin/qemu-arm-static"
	test ! -e "$$stage/usr/sbin/policy-rc.d"
	printf '#!/bin/sh\nexit 101\n' | sudo tee "$$stage/usr/sbin/policy-rc.d" >/dev/null
	sudo chmod 755 "$$stage/usr/sbin/policy-rc.d"
	version="$$(cat "$(WORK)/app-version")"
	sudo cp "$(OUT)/kvmcomm_$${version}_armhf.deb" "$$stage/tmp/rigel-kvmcomm.deb"
	sudo cp "$(OUT)/nanokvm-go_$${version}_armhf.deb" "$$stage/tmp/rigel-app.deb"
	sudo chroot "$$stage" /usr/bin/dpkg -i /tmp/rigel-kvmcomm.deb /tmp/rigel-app.deb
	sudo chroot "$$stage" /usr/bin/dpkg-query -W kvmcomm nanokvm-go v4l-utils
	sudo rm -f "$$stage/usr/sbin/policy-rc.d" "$$stage/usr/bin/qemu-arm-static" "$$stage/tmp/rigel-kvmcomm.deb" "$$stage/tmp/rigel-app.deb"
	sudo tar -zcpf "$(BASE_TAR).new" -C "$$stage" .
	sudo chown "$$(id -u):$$(id -g)" "$(BASE_TAR).new"
	mv "$(BASE_TAR).new" "$(BASE_TAR)"

image: kernel-config rootfs
	@export PATH="$(SDK_BIN):$$PATH"
	sudo env PATH="$$PATH" $(MAKE) -C "$(SDK)/build" p=$(PROJECT) clean
	sudo env PATH="$$PATH" $(MAKE) -C "$(SDK)/build" p=$(PROJECT) all -j$(JOBS)
	for symbol in $(UVC_CONFIG); do grep -qx "CONFIG_$$symbol=y" "$(KCONFIG)" || { echo "Kernel config lost $$symbol"; exit 1; }; done
	rootfs="$(SDK)/build/out/$(PROJECT)/objs/debian_rootfs"
	for path in kvmcomm/ui/rigel_ui kvmcomm/ui/kvm_ui kvmcomm/ui/kvm_ui.sipeed kvmapp/server/NanoKVM-Server; do
	  test -s "$$rootfs/$$path" || { echo "Missing Rigel file: $$path"; exit 1; }
	done
	test "$$(stat -c %u "$$rootfs/etc/passwd")" = 0
	sudo env PATH="$$PATH" $(MAKE) -C "$(SDK)/build" p=$(PROJECT) install
	sudo env PATH="$$PATH" $(MAKE) -C "$(SDK)/build" p=$(PROJECT) axp
	cp "$(SDK)/build/out/"*.axp "$(OUT)/"
	cd "$(SDK)/build/projects/$(PROJECT)"
	sudo -E bash ./gen_sd_image.sh --update --output "$(OUT)/rigel_sd_update.img"
	sudo -E bash ./gen_sd_image.sh --output "$(OUT)/rigel_sdcard.img"
	sudo chown "$$(id -u):$$(id -g)" "$(OUT)/rigel_sd_update.img" "$(OUT)/rigel_sdcard.img"
	cp "$(KCONFIG)" "$(OUT)/kernel.config"
	git -C "$(ROOT)" rev-parse HEAD > "$(OUT)/app-commit.txt"
	git -C "$(SDK)" rev-parse HEAD > "$(OUT)/sdk-commit.txt"
	git -C "$(SDK)" submodule status --recursive > "$(OUT)/sdk-submodules.txt"
	cd "$(OUT)"
	sha256sum *.axp *.img *.deb *.tar.gz latest.json kernel.config > SHA256SUMS
	ls -lh
	@echo "Build complete. No device has been flashed."

verify:
	@cd "$(OUT)"
	sha256sum -c SHA256SUMS
	for symbol in $(UVC_CONFIG); do grep -qx "CONFIG_$$symbol=y" kernel.config; done
