# The relay binary is cross-compiled before deploy (README.md), so the build
# context is one file rather than the whole repository.
FROM scratch
COPY nanolathe-server /nanolathe-server
USER 65532:65532
# 8080 serves the relay; 8081 answers only the platform health check.
EXPOSE 8080 8081
STOPSIGNAL SIGTERM
ENTRYPOINT ["/nanolathe-server"]
ENV GOMEMLIMIT=384MiB GOMAXPROCS=1
CMD ["--listen=:8080", "--websocket", "--behind-tls-proxy", "--max-rooms=128", "--max-connections=512", "--health-listen=:8081"]
