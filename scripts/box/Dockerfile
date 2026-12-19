# The machine an agent gets under sandbox.isolation: container.
#
#   docker build -t kite-box scripts/box
#
# It holds what most projects need to build and test; an agent adds the rest
# itself with sudo apt-get, pip or npm, inside its own machine.
FROM ubuntu:24.04@sha256:b70dd3c4c01054b2d52f59986b17a9b070612a0a8eee1bc8a8dde885bd120e18
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      bash ca-certificates curl wget git openssh-client sudo util-linux procps less \
      build-essential pkg-config make cmake \
      python3 python3-pip python3-venv \
      nodejs npm golang-go \
      ripgrep jq unzip zip xz-utils sqlite3
# The package index stays in the image, so `sudo apt-get install <name>` works
# at once; after a while a package may have moved, and then `sudo apt-get
# update` first.
CMD ["sleep", "infinity"]
