FROM debian:13-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        iproute2 \
        curl \
        openssh-client \
        ca-certificates \
        dnsutils && \
    rm -rf /var/lib/apt/lists/*
