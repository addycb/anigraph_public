FROM certbot/certbot:latest

# Install the Docker CLI at build time so cert renewals do not depend on
# package repositories being available at container startup.
RUN apk add --no-cache docker-cli
