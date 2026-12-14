# Test-only image of tmkms (https://github.com/iqlusioninc/tmkms) with the
# softsign backend, for the TestTMKMS docker e2e test. Never publish it.
#
# tmkms v0.15.0 is the minimum version that can propose Celestia blocks: it
# signs celestia-core's SignRawBytes requests.
FROM docker.io/library/rust:1.88-slim-bookworm AS builder

ARG TMKMS_VERSION=0.15.0

# yubihsm, a mandatory dependency, links libusb.
# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends \
    libusb-1.0-0-dev \
    pkg-config \
    && rm -rf /var/lib/apt/lists/*

RUN cargo install tmkms --version "${TMKMS_VERSION}" --features softsign --locked

FROM docker.io/library/debian:bookworm-slim

# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends \
    libusb-1.0-0 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /usr/local/cargo/bin/tmkms /usr/local/bin/tmkms

CMD ["tmkms", "version"]
