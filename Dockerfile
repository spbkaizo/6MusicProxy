# Start from a scratch image
FROM scratch

# CA roots for the HTTPS upstream
COPY --from=alpine:3 /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

# Copy the statically built Go binary
COPY 6MusicProxy /6MusicProxy

# Set the binary as the entry point
ENTRYPOINT ["/6MusicProxy/6MusicProxy"]
