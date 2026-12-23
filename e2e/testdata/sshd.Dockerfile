FROM debian:13-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        iproute2 \
        iptables \
        openssh-client \
        openssh-server \
        procps \
        sudo && \
    rm -rf /var/lib/apt/lists/*
