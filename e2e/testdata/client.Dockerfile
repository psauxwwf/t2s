FROM alpine:3.22

RUN apk add --no-cache iproute2 curl openssh-client ca-certificates
