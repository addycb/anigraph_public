# Multi-stage build for the Go scraper gRPC server + Vue SPA.

# Stage 1: Build Vue SPA
FROM node:20-alpine AS vue-builder
WORKDIR /app
COPY vue-app/package*.json ./
RUN npm install
COPY vue-app/ .
RUN npm run build

# Stage 2: Build all Go binaries
FROM golang:1.26-alpine AS builder

RUN apk add --no-cache git

WORKDIR /build

# Copy go.mod and go.sum first for layer caching.
COPY backend/go.mod backend/go.sum ./
RUN go mod download

# Copy all source files.
COPY backend/ .

# Build the gRPC server.
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/scraper-server ./cmd/server/

# Build standalone binaries (used by gRPC service implementations).
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/scrape_incremental ./cmd/scrape-incremental/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/preprocess_csv ./cmd/preprocess-csv/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/compute_recommendations ./cmd/compute-recommendations/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/wikidata_qid ./cmd/wikidata-qid/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/wikidata_backfill_props ./cmd/wikidata-backfill-props/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/wikidata_studios ./cmd/wikidata-studios/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/wikipedia_production ./cmd/wikipedia-production/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/wikipedia_studio_content ./cmd/wikipedia-studio-content/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/staff_alternative_names ./cmd/staff-alternative-names/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/backfill_mal_ids ./cmd/backfill-mal-ids/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/sakugabooru_match ./cmd/sakugabooru-match/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/sakugabooru_posts ./cmd/sakugabooru-posts/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/fetch_studio_images ./cmd/fetch-studio-images/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/scrape_reviews ./cmd/scrape-reviews/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/scrape_kitsu_reviews ./cmd/scrape-kitsu-reviews/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/scrape_anilist_users ./cmd/scrape-anilist-users/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/backfill_anilist_review_users ./cmd/backfill-anilist-review-users/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/import_cf_embeddings ./cmd/import-cf-embeddings/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/summarize_reviews ./cmd/summarize-reviews/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/extract_production_notes ./cmd/extract-production-notes/
RUN CGO_ENABLED=0 GOOS=linux go build -o /bin/daily_rabbithole ./cmd/daily-rabbithole/

# Stage 3: Minimal runtime image
FROM alpine:3.19

RUN apk add --no-cache ca-certificates docker-cli ffmpeg

WORKDIR /app/backend

# Copy all binaries from builder.
COPY --from=builder /bin/scraper-server /app/backend/scraper-server
COPY --from=builder /bin/scrape_incremental /app/backend/scrape_incremental
COPY --from=builder /bin/preprocess_csv /app/backend/preprocess_csv
COPY --from=builder /bin/compute_recommendations /app/backend/compute_recommendations
COPY --from=builder /bin/wikidata_qid /app/backend/wikidata_qid
COPY --from=builder /bin/wikidata_backfill_props /app/backend/wikidata_backfill_props
COPY --from=builder /bin/wikidata_studios /app/backend/wikidata_studios
COPY --from=builder /bin/wikipedia_production /app/backend/wikipedia_production
COPY --from=builder /bin/wikipedia_studio_content /app/backend/wikipedia_studio_content
COPY --from=builder /bin/staff_alternative_names /app/backend/staff_alternative_names
COPY --from=builder /bin/backfill_mal_ids /app/backend/backfill_mal_ids
COPY --from=builder /bin/sakugabooru_match /app/backend/sakugabooru_match
COPY --from=builder /bin/sakugabooru_posts /app/backend/sakugabooru_posts
COPY --from=builder /bin/fetch_studio_images /app/backend/fetch_studio_images
COPY --from=builder /bin/scrape_reviews /app/backend/scrape_reviews
COPY --from=builder /bin/scrape_kitsu_reviews /app/backend/scrape_kitsu_reviews
COPY --from=builder /bin/scrape_anilist_users /app/backend/scrape_anilist_users
COPY --from=builder /bin/backfill_anilist_review_users /app/backend/backfill_anilist_review_users
COPY --from=builder /bin/import_cf_embeddings /app/backend/import_cf_embeddings
COPY --from=builder /bin/summarize_reviews /app/backend/summarize_reviews
COPY --from=builder /bin/extract_production_notes /app/backend/extract_production_notes
COPY --from=builder /bin/daily_rabbithole /app/backend/daily_rabbithole

# Copy Vue SPA dist.
COPY --from=vue-builder /app/dist /app/vue-dist

EXPOSE 50051

HEALTHCHECK --interval=10s --timeout=3s --start-period=5s \
  CMD wget -qO- http://localhost:50051/healthz || exit 1

ENTRYPOINT ["/app/backend/scraper-server"]
