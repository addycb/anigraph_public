<!--
  Daily Rabbit Hole page.

  Layout:
    - Top: the rendered reel (autoplay, muted, looping) — the headline
      artifact for the day. Includes a poster fallback and a tap-to-
      unmute control.
    - Middle: audience pill + thesis paragraph (the argument the agent
      committed to before picking anything).
    - Picks list: each row is an AnimeCard linkable to the anime page,
      plus the bridge sentence and an inline clip player. The clips
      stream from /sakuga/... — these files only exist while this day
      is current (GC nukes them after the next daily run).
    - "How this was made" disclosure: agent trace summary (tool calls,
      describe_clip count, any revisions). Makes the curation legible.

  Routes:
    /daily         → most recent artifact (Today endpoint)
    /daily/:date   → specific day; older days have no inline clips
                     (just the reel mp4 + structured text), since the
                     clip files have been GC'd by then.

  Open Graph tags point at the reel mp4 so Discord/Twitter inline-play
  the share card.
-->
<template>
  <v-app>
    <AppBar />
    <v-main>
      <v-container v-if="loading" class="d-flex justify-center align-center" style="min-height: 60vh">
        <v-progress-circular indeterminate color="primary" />
      </v-container>

      <v-container v-else-if="error" class="text-center" style="min-height: 60vh; padding-top: 80px">
        <v-icon size="64" color="grey">mdi-movie-off-outline</v-icon>
        <h2 class="text-h5 mt-4">{{ error }}</h2>
        <p class="text-body-2 text-medium-emphasis mt-2">A new Rabbit Hole is published every day at 03:00 UTC.</p>
      </v-container>

      <template v-else-if="artifact">
        <!-- Headline: video reel for rabbit_hole; OG card for pair/path.
             Archived days (older than the file-retention window) have
             reel_available=false / poster_available=false, in which case
             we show a placeholder and let the structured payload below
             carry the artifact. -->
        <div
          v-if="artifact.kind === 'rabbit_hole' && artifact.reel_available && artifact.reel_path"
          class="reel-wrapper"
        >
          <video
            ref="videoEl"
            class="reel-video"
            :poster="artifact.poster_available ? artifact.poster_path : undefined"
            :src="artifact.reel_path"
            autoplay
            muted
            playsinline
            loop
          ></video>
          <button class="unmute-btn" :aria-label="muted ? 'Unmute' : 'Mute'" @click="toggleMute">
            <v-icon size="20">{{ muted ? 'mdi-volume-off' : 'mdi-volume-high' }}</v-icon>
          </button>
        </div>
        <!-- pair/path: native HTML layout. Title + audience appear
             ABOVE the cover grid (so the page reads top-down: argument,
             then evidence). Covers are fetched per-pick from
             /api/anime/{id}, same call as the title lookup. -->
        <template v-else-if="artifact.kind === 'pair' || artifact.kind === 'path'">
          <v-container class="card-header" style="max-width: 880px">
            <h1 class="card-title mb-0">{{ payload.title }}</h1>
          </v-container>
          <div :class="['card-layout', `card-layout--${artifact.kind}`]">
            <div v-for="pick in payload.picks" :key="pick.anime_id" class="card-pick">
              <RouterLink :to="`/anime/${pick.anime_id}`" class="card-pick-link">
                <img
                  v-if="animeCovers[pick.anime_id]"
                  class="card-pick-cover"
                  :src="animeCovers[pick.anime_id]"
                  :alt="animeTitles[pick.anime_id] || `Anime ${pick.anime_id}`"
                  loading="lazy"
                />
                <div v-else class="card-pick-cover card-pick-cover--missing">
                  <v-icon size="32" color="grey">mdi-image-off-outline</v-icon>
                </div>
                <div class="card-pick-meta">
                  <span class="card-pick-title">{{ animeTitles[pick.anime_id] || `Anime #${pick.anime_id}` }}</span>
                  <span v-if="animeYears[pick.anime_id]" class="card-pick-year">{{ animeYears[pick.anime_id] }}</span>
                </div>
              </RouterLink>
            </div>
          </div>
        </template>
        <div v-else class="archived-wrapper">
          <v-icon size="48" color="grey">mdi-archive-outline</v-icon>
          <p class="text-body-2 text-medium-emphasis mt-2">
            The {{ artifact.kind === 'rabbit_hole' ? 'reel' : 'share card' }}
            for this day is no longer available — the artifact below remains.
          </p>
        </div>

        <div class="article-column">
          <!-- rabbit_hole renders title here too (above thesis); for
               pair/path only the audience pill sits here, below the
               posters, since the title already appeared above them. -->
          <template v-if="artifact.kind === 'rabbit_hole'">
            <div class="audience-pill">
              {{ displayAudience(payload.audience) }}
            </div>
            <h1 class="feature-title mt-3 mb-4">{{ payload.title }}</h1>
          </template>
          <div v-else class="audience-pill mb-4">
            {{ displayAudience(payload.audience) }}
          </div>
          <article class="thesis-article">
            <p
              v-for="(para, i) in thesisParagraphs"
              :key="i"
              :class="['thesis-paragraph', { 'thesis-paragraph--lead': i === 0 }]"
            >
              {{ para }}
            </p>
          </article>

          <v-divider class="my-8" />

          <!-- Picks. Each row is a destination card (number + title +
               year + clip). The bridge_sentence describes the move FROM
               this pick TO the next, so it renders as an interstitial
               connector sitting in the gap between this card and the
               next one — not as a blurb owned by the title above it. The
               final pick's bridge is a closer (it refers backward), so
               it's styled as a payoff rather than a forward connector. -->
          <div class="picks-list">
            <template v-for="(pick, idx) in payload.picks" :key="pick.anime_id">
              <div class="pick-card">
                <div class="pick-index">{{ idx + 1 }}</div>
                <div class="pick-body">
                  <RouterLink :to="`/anime/${pick.anime_id}`" class="text-decoration-none">
                    <h3 class="pick-title">
                      {{ animeTitles[pick.anime_id] || `Anime #${pick.anime_id}` }}
                    </h3>
                  </RouterLink>
                  <span v-if="animeYears[pick.anime_id]" class="pick-year">
                    {{ animeYears[pick.anime_id] }}
                  </span>
                  <!-- For rabbit_hole/pair the bridge describes THIS pick
                       (the clip's role / the connection), so it stays under
                       the title. For path it's a forward transition and
                       renders as the connector below instead. -->
                  <p v-if="!isPath && pick.bridge_sentence" class="bridge-sentence">
                    {{ pick.bridge_sentence }}
                  </p>
                  <video
                    v-if="
                      artifact &&
                      artifact.kind === 'rabbit_hole' &&
                      artifact.reel_available &&
                      isTodayArtifact &&
                      pick.clip_ext
                    "
                    class="pick-clip"
                    :src="`/sakuga/${pick.clip_post_id % 100}/${pick.clip_post_id}.${pick.clip_ext}`"
                    autoplay
                    muted
                    playsinline
                    loop
                    preload="metadata"
                    @error="onClipError($event, pick.clip_post_id)"
                  ></video>
                </div>
              </div>
              <!-- Path only: bridge_sentence is the lineage to the next
                   pick, so render it as an interstitial connector between
                   cards. The final pick's bridge is a closer (refers back),
                   styled as a payoff rather than a forward hop. -->
              <div
                v-if="isPath && pick.bridge_sentence"
                :class="['pick-bridge', { 'pick-bridge--closer': idx === payload.picks.length - 1 }]"
              >
                <p class="pick-bridge-text">{{ pick.bridge_sentence }}</p>
              </div>
            </template>
          </div>
        </div>
      </template>
    </v-main>
  </v-app>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { useRoute } from 'vue-router';
import { api, type ApiResponse } from '@/utils/api';
import AppBar from '@/components/AppBar.vue';

interface Pick {
  anime_id: number;
  bridge_sentence: string;
  clip_post_id: number;
  clip_ext?: string;
  // Baked into the payload at artifact-creation time (computed once per
  // day). Absent on artifacts created before this was added — those fall
  // back to the per-pick /anime/{id} fetch.
  title?: string;
  cover?: string;
  year?: number | null;
}
interface Payload {
  title: string;
  audience: string;
  thesis_paragraph: string;
  picks: Pick[];
}
interface Artifact {
  date: string;
  kind: 'rabbit_hole' | 'pair' | 'path';
  reel_path: string | null;
  poster_path: string;
  reel_available: boolean;
  poster_available: boolean;
  payload: Payload;
  created_at: string;
}

const route = useRoute();
const loading = ref(true);
const error = ref<string | null>(null);
const artifact = ref<Artifact | null>(null);
const animeTitles = ref<Record<number, string>>({});
const animeCovers = ref<Record<number, string>>({});
const animeYears = ref<Record<number, number | null>>({});
const videoEl = ref<HTMLVideoElement | null>(null);
const muted = ref(true);

const payload = computed<Payload>(
  () => artifact.value?.payload ?? { title: '', audience: '', thesis_paragraph: '', picks: [] },
);
const thesisParagraphs = computed<string[]>(() => {
  // The agent emits 2–3 paragraphs separated by blank lines (\n\n). If
  // it falls back to a single block (older artifacts, agent slip), the
  // whole thing renders as one paragraph — still readable.
  const raw = (payload.value.thesis_paragraph || '').replace(/\r\n/g, '\n');
  return raw
    .split(/\n\s*\n/)
    .map(s => s.trim())
    .filter(Boolean);
});
const isPath = computed(() => artifact.value?.kind === 'path');
const isTodayArtifact = computed(() => {
  if (!artifact.value) return false;
  const today = new Date().toISOString().slice(0, 10);
  return artifact.value.date === today;
});

async function load(dateParam: string | undefined) {
  loading.value = true;
  error.value = null;
  try {
    const path = dateParam ? `/daily/${dateParam}` : '/daily/today';
    artifact.value = await api<Artifact>(path);
    // Seed titles/covers/years from the server-enriched picks_meta so
    // they're present on first paint (no "Anime #id" placeholder flash).
    // fetchPickTitles() then backfills anything the server couldn't resolve.
    seedPickMeta();
    fetchPickTitles();
    updateOgTags();
  } catch {
    artifact.value = null;
    error.value = dateParam ? `No Rabbit Hole for ${dateParam}` : "Today's Rabbit Hole isn't ready yet";
  } finally {
    loading.value = false;
  }
}

function seedPickMeta() {
  if (!artifact.value) return;
  // Title/cover/year are baked into each pick at creation time. Seed from
  // them so the cards paint immediately; fetchPickTitles() backfills any
  // pick (older artifacts) that lacks them.
  const titles: Record<number, string> = {};
  const covers: Record<number, string> = {};
  const years: Record<number, number | null> = {};
  for (const p of artifact.value.payload.picks) {
    if (p.title) titles[p.anime_id] = p.title;
    if (p.cover) covers[p.anime_id] = p.cover;
    years[p.anime_id] = p.year ?? null;
  }
  animeTitles.value = titles;
  animeCovers.value = covers;
  animeYears.value = years;
}

async function fetchPickTitles() {
  if (!artifact.value) return;
  // Backfill only picks the server-side enrichment (picks_meta) couldn't
  // resolve — title missing or cover empty. For a fully-enriched artifact
  // this fires zero requests.
  const pending = artifact.value.payload.picks.filter(
    p => !animeTitles.value[p.anime_id] || !animeCovers.value[p.anime_id],
  );
  if (pending.length === 0) return;
  const titles: Record<number, string> = { ...animeTitles.value };
  const covers: Record<number, string> = { ...animeCovers.value };
  const years: Record<number, number | null> = { ...animeYears.value };
  await Promise.all(
    pending.map(async p => {
      try {
        const env = await api<
          ApiResponse<{
            title?: string;
            title_english?: string;
            title_romaji?: string;
            coverImage?: string;
            coverImage_large?: string;
            coverImage_extraLarge?: string;
            seasonYear?: number | null;
          }>
        >(`/anime/${p.anime_id}`);
        const a = env.data;
        titles[p.anime_id] = a.title_english || a.title_romaji || a.title || `Anime #${p.anime_id}`;
        covers[p.anime_id] = a.coverImage_large || a.coverImage_extraLarge || a.coverImage || '';
        years[p.anime_id] = a.seasonYear ?? null;
      } catch {
        titles[p.anime_id] = `Anime #${p.anime_id}`;
        covers[p.anime_id] = '';
        years[p.anime_id] = null;
      }
    }),
  );
  animeTitles.value = titles;
  animeCovers.value = covers;
  animeYears.value = years;
}

function toggleMute() {
  if (!videoEl.value) return;
  videoEl.value.muted = !videoEl.value.muted;
  muted.value = videoEl.value.muted;
}

function displayAudience(audience: string): string {
  // Render the audience as a "For …" pill. Trust the agent's phrasing
  // for the noun ("viewers who", "fans of", "anyone who"), and only
  // prepend "For " if it isn't already there. The earlier strip-and-
  // replace logic produced "For viewers who fans of mecha" when the
  // agent wrote "For fans of mecha" — bad enough to ditch.
  const s = audience.trim();
  if (!s) return '';
  if (/^for\b/i.test(s)) return s;
  return `For ${s}`;
}

function onClipError(_e: Event, postId: number) {
  // Clip file missing (likely GC'd); silently hide the player.
  const el = _e.target as HTMLVideoElement | null;
  if (el) el.style.display = 'none';
  console.warn(`clip ${postId} missing on disk`);
}

function updateOgTags() {
  if (!artifact.value) return;
  const a = artifact.value;
  const set = (prop: string, value: string) => {
    let el = document.querySelector(`meta[property="${prop}"]`) as HTMLElement | null;
    if (!el) {
      el = document.createElement('meta');
      el.setAttribute('property', prop);
      document.head.appendChild(el);
    }
    el.setAttribute('content', value);
  };
  set('og:title', a.payload.title);
  set('og:description', a.payload.thesis_paragraph);
  if (a.kind === 'rabbit_hole' && a.reel_path) {
    set('og:type', 'video.other');
    set('og:video', a.reel_path);
  } else {
    // Pair/path: image-only share card. og:image alone is what
    // Twitter/Discord pick up for the inline preview.
    set('og:type', 'article');
  }
  set('og:image', a.poster_path);
  document.title = `${a.payload.title} — AniGraph Daily`;
}

onMounted(() => load(route.params.date as string | undefined));
watch(
  () => route.params.date,
  d => load(d as string | undefined),
);
</script>

<style scoped>
.reel-wrapper {
  position: relative;
  width: 100%;
  background: #000;
}
.card-header {
  padding-top: 48px;
  padding-bottom: 8px;
  text-align: center;
}
.card-header .audience-pill {
  margin: 0 auto;
}
.card-title,
.feature-title {
  font-family: 'Iowan Old Style', 'Georgia', 'Times New Roman', serif;
  font-weight: 700;
  font-size: clamp(1.8rem, 3.2vw, 2.6rem);
  line-height: 1.15;
  letter-spacing: -0.015em;
}
.card-layout {
  display: grid;
  gap: 32px;
  justify-content: center;
  /* align-items: start so every cover sits flush at the top of its row.
     With `end`, the row track grows to the tallest card (a multi-line
     title) and shorter cards get pushed down, misaligning the covers. */
  align-items: start;
  padding: 24px 24px 56px;
}
.card-layout--pair {
  grid-template-columns: repeat(2, minmax(180px, 280px));
}
.card-layout--path {
  grid-template-columns: repeat(5, minmax(120px, 180px));
}
.card-pick-link {
  display: block;
  text-decoration: none;
  color: inherit;
}
.card-pick-cover {
  width: 100%;
  aspect-ratio: 2 / 3;
  object-fit: cover;
  border-radius: 8px;
  box-shadow: 0 10px 28px rgba(0, 0, 0, 0.18);
  display: block;
  transition:
    transform 0.18s ease,
    box-shadow 0.18s ease;
}
.card-pick-link:hover .card-pick-cover {
  transform: translateY(-2px);
  box-shadow: 0 14px 32px rgba(0, 0, 0, 0.22);
}
.card-pick-cover--missing {
  background: rgba(var(--v-theme-on-surface), 0.06);
  display: flex;
  align-items: center;
  justify-content: center;
}
.card-pick-meta {
  margin-top: 14px;
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 2px;
}
.card-pick-title {
  color: rgba(var(--v-theme-on-surface), 0.95);
  font-weight: 600;
  font-size: 0.98rem;
  line-height: 1.25;
}
.card-pick-year {
  color: rgba(var(--v-theme-on-surface), 0.55);
  font-size: 0.82rem;
}
@media (max-width: 600px) {
  .card-layout--path {
    grid-template-columns: repeat(2, minmax(120px, 1fr));
  }
}
.archived-wrapper {
  background: rgba(var(--v-theme-on-surface), 0.04);
  text-align: center;
  padding: 48px 16px;
}
.reel-video {
  width: 100%;
  max-height: 70vh;
  display: block;
  margin: 0 auto;
}
.unmute-btn {
  position: absolute;
  right: 16px;
  bottom: 16px;
  background: rgba(0, 0, 0, 0.6);
  color: #fff;
  border: none;
  border-radius: 999px;
  width: 40px;
  height: 40px;
  cursor: pointer;
  display: flex;
  align-items: center;
  justify-content: center;
}
.audience-pill {
  display: inline-block;
  max-width: 100%;
  font-size: 0.95rem;
  font-weight: 500;
  letter-spacing: 0.01em;
  text-transform: none;
  line-height: 1.4;
  background: rgba(var(--v-theme-primary), 0.1);
  color: rgba(var(--v-theme-on-surface), 0.82);
  border: 1px solid rgba(var(--v-theme-primary), 0.22);
  padding: 10px 18px;
  border-radius: 12px;
}
/* The whole article column below the hero: audience kicker, thesis,
   divider, and the numbered picks all share the same 66ch measure
   and the same left edge. This is the magazine "feature article"
   pattern — single column, generous whitespace, consistent rhythm. */
.article-column {
  max-width: 66ch;
  margin: 0 auto;
  padding: 56px 16px 80px;
}
.thesis-article {
  /* Constraint now lives on .article-column; this is just a wrapper
     for the paragraph stack. */
}
.thesis-paragraph {
  font-family: 'Iowan Old Style', 'Georgia', 'Times New Roman', serif;
  font-size: 1.18rem;
  line-height: 1.62;
  color: rgba(var(--v-theme-on-surface), 0.92);
  margin: 0 0 1.1em;
  hyphens: auto;
  text-wrap: pretty;
}
.thesis-paragraph:last-child {
  margin-bottom: 0;
}
.thesis-paragraph--lead {
  font-size: 1.28rem;
  line-height: 1.55;
  color: rgba(var(--v-theme-on-surface), 0.98);
}
@media (max-width: 600px) {
  .thesis-paragraph {
    font-size: 1.05rem;
    line-height: 1.55;
  }
  .thesis-paragraph--lead {
    font-size: 1.15rem;
  }
}
/* Magazine-style numbered picks: no dividers, generous vertical
   rhythm, large lightweight serif numeral. */
.picks-list {
  display: flex;
  flex-direction: column;
  gap: 56px;
}
/* Destination card: numeral + title + year + clip. Tight internal
   rhythm; the loose vertical spacing is carried by .pick-card margins
   so the interstitial bridge nests between consecutive cards. */
.pick-card {
  display: flex;
  gap: 28px;
  align-items: flex-start;
  margin-top: 44px;
}
.picks-list > .pick-card:first-child {
  margin-top: 0;
}
.pick-index {
  font-family: 'Iowan Old Style', 'Georgia', 'Times New Roman', serif;
  font-feature-settings:
    'lnum' 0,
    'onum' 1; /* oldstyle figures if supported */
  font-size: 3.2rem;
  font-weight: 300;
  line-height: 1;
  color: rgba(var(--v-theme-on-surface), 0.32);
  min-width: 58px;
}
.pick-body {
  flex: 1;
  min-width: 0;
}
.pick-title {
  font-family: inherit;
  font-size: 1.35rem;
  font-weight: 600;
  line-height: 1.25;
  letter-spacing: -0.005em;
  margin-bottom: 2px;
}
.pick-title:hover {
  text-decoration: underline;
}
.pick-year {
  display: block;
  font-size: 0.9rem;
  color: rgba(var(--v-theme-on-surface), 0.5);
  margin-bottom: 10px;
}
/* rabbit_hole/pair: pick-owned bridge under the title (describes this
   pick, not a hop to the next). */
.bridge-sentence {
  font-family: 'Iowan Old Style', 'Georgia', 'Times New Roman', serif;
  font-size: 1.1rem;
  line-height: 1.6;
  color: rgba(var(--v-theme-on-surface), 0.86);
  max-width: 66ch;
  margin: 0 0 14px;
  text-wrap: pretty;
}
/* Interstitial connector: the bridge text lives in the gap between this
   card and the next. Indented to align under the title (numeral width +
   gap) with a left thread-line, and muted so it reads as connective
   tissue rather than a description owned by the title above. */
.pick-bridge {
  margin: 16px 0 0 86px;
  padding-left: 20px;
  border-left: 2px solid rgba(var(--v-theme-on-surface), 0.16);
}
.pick-bridge-text {
  font-family: 'Iowan Old Style', 'Georgia', 'Times New Roman', serif;
  font-size: 1.05rem;
  line-height: 1.6;
  color: rgba(var(--v-theme-on-surface), 0.66);
  max-width: 66ch;
  margin: 0;
  text-wrap: pretty;
}
/* Final bridge is a payoff, not a forward hop: primary-tinted thread and
   fuller-emphasis text so the chain reads as arriving somewhere. */
.pick-bridge--closer {
  border-left-color: rgba(var(--v-theme-primary), 0.5);
}
.pick-bridge--closer .pick-bridge-text {
  color: rgba(var(--v-theme-on-surface), 0.9);
}
@media (max-width: 600px) {
  .pick-card {
    gap: 18px;
    margin-top: 32px;
  }
  .pick-index {
    font-size: 2.4rem;
    min-width: 44px;
  }
  .pick-title {
    font-size: 1.2rem;
  }
  .bridge-sentence {
    font-size: 1rem;
  }
  .pick-bridge {
    margin-left: 62px;
    padding-left: 14px;
  }
  .pick-bridge-text {
    font-size: 1rem;
  }
}
.pick-clip {
  width: 100%;
  max-width: 640px;
  border-radius: 6px;
  background: #000;
}
</style>
