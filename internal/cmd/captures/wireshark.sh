#!/bin/sh
# SPDX-License-Identifier: MIT
#
# wireshark.sh <directory> builds tshark from the published source, with the
# version and checksum below, and installs it there. It is for the nightly job:
# no distribution has this version in a release that stays as it is.
set -eu
version=5.0.1 # wireshark in main.go
sha256=5be0b0432a0d9db9a178d71ac3f58b7fc6b53471bfcbdd18be93d4caf79aa251
to=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
curl -fsSL --retry 5 --retry-delay 5 -o source.tar.xz "https://www.wireshark.org/download/src/all-versions/wireshark-$version.tar.xz"
echo "$sha256  source.tar.xz" | sha256sum -c -
tar xf source.tar.xz
off=""
for program in wireshark stratoshark strato rawshark dumpcap text2pcap mergecap reordercap editcap capinfos captype randpkt dftest dcerpcidl2wrs mmdbresolve sharkd androiddump sshdump ciscodump dpauxmon randpktdump wifidump udpdump sdjournal etwdump falcodump; do
	off="$off -DBUILD_$program=OFF"
done
# shellcheck disable=SC2086 # a list of options
cmake -G Ninja -S "wireshark-$version" -B build -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$to" -DENABLE_LUA=OFF -DBUILD_tshark=ON $off >cmake.log || { tail -50 cmake.log; exit 1; }
ninja -C build >ninja.log || { tail -50 ninja.log; exit 1; }
cmake --install build >install.log || { tail -20 install.log; exit 1; }
"$to/bin/tshark" --version | head -1
# The dissectors of ADS and EtherCAT are plugins.
"$to/bin/tshark" -G protocols >protocols
for protocol in ams ecat; do
	cut -f3 protocols | grep -qx "$protocol" || { echo "tshark has no $protocol" >&2; exit 1; }
done
