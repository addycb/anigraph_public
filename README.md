# Anigraph

Anime discovery platform with graph-based exploration.

## Architecture

- **Backend**: Go (chi router, ConnectRPC, pgx)
- **Frontend**: Vue 3 + TypeScript + Vuetify (vue-app/)
- **Pipeline**: Python NLP pipeline for cultural analysis (pipeline/)
- **Databases**: PostgreSQL 16, Neo4j, Elasticsearch 8.11
- **Deployment**: Docker Compose (nginx reverse proxy)

## Prerequisites

- Docker (version 20.10 or higher)
- Docker Compose (version 2.0 or higher)

## Quick Start

1. **Set up environment variables**:
   ```bash
   cp .env.example .env
   ```

2. **Build and start the services**:
   ```bash
   docker-compose -f docker-compose-dev.yml up -d
   ```

3. **Access the application**:
   - Main application: http://localhost
   - Neo4j Browser: http://localhost:7474
   - Elasticsearch: http://localhost:9200

## Project Structure

```
anigraph/
├── backend/                # Go backend (cmd/, internal/, migrations/)
├── vue-app/                # Vue 3 SPA
├── pipeline/               # Python NLP pipeline (phases 1-4)
├── proto/                  # Protobuf definitions (ConnectRPC)
├── nginx/                  # Nginx reverse proxy configs
├── neo4j/                  # Neo4j Docker setup
├── docker-compose-dev.yml
└── docker-compose-prod.yml
```

## License

MIT
