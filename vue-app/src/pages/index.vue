<template>
  <v-app>
    <AppBar clickable-title search-handled @title-click="scrollToTop" @search-click="focusPageSearch" />

    <v-main class="main-page">
      <canvas ref="graphCanvas" class="bg-graph-canvas"></canvas>
      <div class="landing-container">
        <!-- Toast -->
        <div class="toast-slice">
          <div class="toast-hero">
            <p class="toast-kicker">155,000+ anime indexed</p>
            <h1 class="toast-heading">See how anime connect</h1>
            <p class="toast-subline">Trace connections through shared people, themes, and visual style.</p>
          </div>

          <!-- Search bar -->
          <div ref="toastSearchEl" class="toast-search">
            <SearchBar
              ref="pageSearchBar"
              floating
              show-arrow-button
              density="comfortable"
              hide-details
              label=""
              placeholder="Search anime, staff, studios, tags..."
              tracking-source="index"
              @search="handleSearch"
            />
          </div>

          <div class="features-grid features-grid--primary">
            <!-- Card 1: Staff Connections -->
            <div class="feature-card" @click="openOverlay('staff')">
              <div class="feature-visual">
                <div class="mini-graph">
                  <img
                    src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx1-GCsPm7waJ4kS.png"
                    alt="Cowboy Bebop"
                    class="mini-cover"
                  />
                  <div class="mini-edge">
                    <div class="mini-edge-line"></div>
                    <span class="mini-edge-label">10+ staff</span>
                    <div class="mini-edge-line"></div>
                  </div>
                  <img
                    src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx205-7tHVFu6dPBm9.png"
                    alt="Samurai Champloo"
                    class="mini-cover"
                  />
                </div>
              </div>
              <div class="feature-info">
                <h3 class="feature-title">Staff Connections</h3>
                <p class="feature-desc">See who links two anime.</p>
              </div>
            </div>

            <!-- Card 2: Taste Profile -->
            <div class="feature-card" @click="openOverlay('taste')">
              <div class="feature-visual">
                <div class="mini-taste">
                  <MiniTasteRing />
                  <v-icon size="26" color="primary" class="mini-taste-heart">mdi-heart</v-icon>
                </div>
              </div>
              <div class="feature-info">
                <h3 class="feature-title">Your Taste</h3>
                <p class="feature-desc">Turn favorites into better picks.</p>
              </div>
            </div>

            <!-- Card 3: Description Similarity -->
            <div class="feature-card" @click="openOverlay('similarity')">
              <div class="feature-visual">
                <div class="mini-sim">
                  <img
                    src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx21827-ubzq619ZA2E9.png"
                    alt="Violet Evergarden"
                    class="mini-cover"
                  />
                  <div class="mini-sim-score">
                    <MiniSimRing />
                    <span class="mini-pct">93%</span>
                  </div>
                  <img
                    src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx99457-OD0xtM8NlHNQ.png"
                    alt="Maquia"
                    class="mini-cover"
                  />
                </div>
              </div>
              <div class="feature-info">
                <h3 class="feature-title">Similar by Theme</h3>
                <p class="feature-desc">Find close matches in tone.</p>
              </div>
            </div>
          </div>

          <button class="features-more-toggle" @click="showMoreFeatures = !showMoreFeatures">
            <v-icon size="14" class="features-more-icon" :class="{ 'features-more-icon--open': showMoreFeatures }"
              >mdi-chevron-down</v-icon
            >
            {{ showMoreFeatures ? 'Less' : 'More tools' }}
          </button>

          <CollapsiblePanel :open="showMoreFeatures">
            <div class="features-more-content">
              <div class="features-grid features-grid--secondary">
                <!-- Visual OP Matching -->
                <div class="feature-card" @click="openOverlay('opsimilar')">
                  <div class="feature-visual">
                    <div class="mini-op">
                      <MiniOpGridEye />
                    </div>
                  </div>
                  <div class="feature-info">
                    <h3 class="feature-title">Visual OP Matching</h3>
                    <p class="feature-desc">Match openings by visual mood.</p>
                  </div>
                </div>

                <!-- Filter & Discover -->
                <div class="feature-card" @click="openOverlay('filter')">
                  <div class="feature-visual">
                    <div class="mini-filters">
                      <div class="mini-chips">
                        <span
                          v-for="genre in ['Action', 'Romance', 'Sci-Fi', 'Fantasy', 'Drama', 'Sports']"
                          :key="genre"
                          class="mini-chip"
                          :class="{ 'mini-chip--highlighted': highlightedChip === genre }"
                          @click.stop="handleChipClick(genre)"
                          >{{ genre }}</span
                        >
                      </div>
                    </div>
                  </div>
                  <div class="feature-info">
                    <h3 class="feature-title">Filter & Discover</h3>
                    <p class="feature-desc">Narrow by tags, years, and format.</p>
                  </div>
                </div>

                <!-- Review Shape -->
                <div class="feature-card" @click="openOverlay('radar')">
                  <div class="feature-visual">
                    <RadarChart
                      :axes="cowboyBebopAxes"
                      :max-radius="80"
                      :label-offset="20"
                      :show-labels="false"
                      :show-tooltips="false"
                      max-width="160px"
                      :stroke-width="2"
                      :dot-radius="3"
                    />
                  </div>
                  <div class="feature-info">
                    <h3 class="feature-title">Review Shape</h3>
                    <p class="feature-desc">See the pattern in real reviews.</p>
                  </div>
                </div>
              </div>
            </div>
          </CollapsiblePanel>
        </div>
      </div>

      <!-- Feature Overlay — v-show keeps DOM alive so video elements retain their buffer -->
      <transition name="overlay-fade" @after-leave="displayedOverlay = null">
        <div v-show="activeOverlay" class="feature-overlay" @click.self="closeOverlay">
          <div class="overlay-card">
            <button class="overlay-close" @click="closeOverlay">
              <v-icon size="24">mdi-close</v-icon>
            </button>

            <!-- Staff Connections Overlay -->
            <template v-if="displayedOverlay === 'staff'">
              <h2 class="overlay-title">Staff Connections <v-icon size="28" color="primary">mdi-graph</v-icon></h2>
              <p class="overlay-body">
                Every anime page includes an interactive graph showing which other anime share creative staff:
                directors, writers, animators, composers, and more.
              </p>
              <div class="overlay-visual overlay-staff-visual">
                <div class="overlay-staff-example">
                  <div class="overlay-staff-pair">
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx1-GCsPm7waJ4kS.png"
                      class="overlay-cover"
                      title="Cowboy Bebop"
                    />
                    <div class="overlay-staff-lines">
                      <div class="staff-line">
                        <span class="staff-role">Storyboard</span><span class="staff-name">Shinichiro Watanabe</span>
                      </div>
                      <div class="staff-line">
                        <span class="staff-role">Script</span><span class="staff-name">Dai Satou</span>
                      </div>
                      <div class="staff-line">
                        <span class="staff-role">Music Director</span><span class="staff-name">Shirou Sasaki</span>
                      </div>
                      <div class="staff-line">
                        <span class="staff-role">Key Animation</span><span class="staff-name">+7 more</span>
                      </div>
                    </div>
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx205-7tHVFu6dPBm9.png"
                      class="overlay-cover"
                      title="Samurai Champloo"
                    />
                  </div>
                </div>
              </div>
              <p class="overlay-subtext">
                The connection graph visualizes how anime are linked through the people who made them. Hover any node to
                see shared roles, filter by role type, and discover unexpected creative lineages.
              </p>
              <v-btn color="primary" rounded="lg" class="overlay-cta" @click="navigateFromOverlay('/anime/1#graph')">
                See staff graph
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </template>

            <!-- Descriptive Profile Overlay -->
            <template v-if="displayedOverlay === 'radar'">
              <h2 class="overlay-title">Review Shape <v-icon size="28" color="primary">mdi-radar</v-icon></h2>
              <p class="overlay-body">
                We analyze how each anime is described by reviewers and critics, then map it onto thematic axes to build
                a unique fingerprint.
              </p>
              <div class="overlay-visual overlay-radar-visual">
                <RadarChart :axes="cowboyBebopAxes" max-width="320px" :stroke-width="2.5" label-size="12px" />
                <p class="overlay-radar-caption">Cowboy Bebop: high on nuance, edge, and nihilism</p>
              </div>
              <p class="overlay-subtext">
                Each axis is a spectrum (e.g. "nuanced vs. generic"). The shape shows what makes a show distinctive —
                compare profiles at a glance.
              </p>
              <v-btn
                color="primary"
                rounded="lg"
                class="overlay-cta"
                @click="navigateFromOverlay('/anime/1#descriptive-profile')"
              >
                See profile
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </template>

            <!-- Similarity Overlay -->
            <template v-if="displayedOverlay === 'similarity'">
              <h2 class="overlay-title">
                Review Similarity <v-icon size="28" color="primary">mdi-vector-radius</v-icon>
              </h2>
              <p class="overlay-body">
                We turn the language reviewers use about each anime into a high-dimensional vector and compare them
                using cosine similarity. Anime that get talked about in similar ways surface as matches, even across
                different genres.
              </p>
              <div class="overlay-visual overlay-sim-visual">
                <div class="overlay-sim-examples">
                  <div class="overlay-sim-row">
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx21827-ubzq619ZA2E9.png"
                      class="overlay-sim-cover"
                      title="Violet Evergarden"
                    />
                    <div class="overlay-sim-info">
                      <span class="overlay-sim-name" title="Violet Evergarden">Violet Evergarden</span>
                      <div class="overlay-sim-bar-track">
                        <div class="overlay-sim-bar-fill" style="width: 93%"></div>
                      </div>
                    </div>
                    <span class="overlay-sim-pct">93%</span>
                    <div class="overlay-sim-info overlay-sim-info--right">
                      <span class="overlay-sim-name" title="Maquia">Maquia</span>
                    </div>
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx99457-OD0xtM8NlHNQ.png"
                      class="overlay-sim-cover"
                      title="Maquia: When the Promised Flower Blooms"
                    />
                  </div>
                  <div class="overlay-sim-row">
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx21827-ubzq619ZA2E9.png"
                      class="overlay-sim-cover"
                      title="Violet Evergarden"
                    />
                    <div class="overlay-sim-info">
                      <span class="overlay-sim-name" title="Violet Evergarden">Violet Evergarden</span>
                      <div class="overlay-sim-bar-track">
                        <div class="overlay-sim-bar-fill" style="width: 87%"></div>
                      </div>
                    </div>
                    <span class="overlay-sim-pct">87%</span>
                    <div class="overlay-sim-info overlay-sim-info--right">
                      <span class="overlay-sim-name" title="5 Centimeters per Second">5 Centimeters per Second</span>
                    </div>
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx1689-rJKhjLEjQHSy.jpg"
                      class="overlay-sim-cover"
                      title="5 Centimeters per Second"
                    />
                  </div>
                </div>
              </div>
              <p class="overlay-subtext">
                Every anime page shows its closest matches ranked by similarity score. These two score 93% because
                reviewers consistently talk about both in terms of loss, emotional letters, and finding purpose through
                connection.
              </p>
              <v-btn
                color="primary"
                rounded="lg"
                class="overlay-cta"
                @click="navigateFromOverlay('/anime/21827#similar-anime')"
              >
                See similar anime
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </template>

            <!-- Filter Overlay -->
            <template v-if="displayedOverlay === 'filter'">
              <h2 class="overlay-title">
                Filter & Discover <v-icon size="28" color="primary">mdi-filter-variant</v-icon>
              </h2>
              <p class="overlay-body">
                Our database indexes 155,000+ anime with rich metadata. Search and filter by any combination of criteria
                to find exactly what you're looking for.
              </p>
              <div class="overlay-visual overlay-filter-visual">
                <div class="overlay-filter-grid">
                  <div class="overlay-filter-group">
                    <span class="overlay-filter-label">Genres</span>
                    <div class="overlay-filter-chips">
                      <span class="overlay-fchip">Action</span>
                      <span class="overlay-fchip">Romance</span>
                      <span class="overlay-fchip">Sci-Fi</span>
                      <span class="overlay-fchip">Fantasy</span>
                      <span class="overlay-fchip">Horror</span>
                      <span class="overlay-fchip">Sports</span>
                    </div>
                  </div>
                  <div class="overlay-filter-group">
                    <span class="overlay-filter-label">Format</span>
                    <div class="overlay-filter-chips">
                      <span class="overlay-fchip">TV</span>
                      <span class="overlay-fchip">Movie</span>
                      <span class="overlay-fchip">OVA</span>
                      <span class="overlay-fchip">ONA</span>
                    </div>
                  </div>
                  <div class="overlay-filter-group">
                    <span class="overlay-filter-label">Also filter by</span>
                    <div class="overlay-filter-chips">
                      <span class="overlay-fchip overlay-fchip--outline">Tags</span>
                      <span class="overlay-fchip overlay-fchip--outline">Studios</span>
                      <span class="overlay-fchip overlay-fchip--outline">Year</span>
                      <span class="overlay-fchip overlay-fchip--outline">Score</span>
                      <span class="overlay-fchip overlay-fchip--outline">Staff</span>
                    </div>
                  </div>
                </div>
              </div>
              <v-btn color="primary" rounded="lg" class="overlay-cta" @click="navigateFromOverlay('/home')">
                Open Advanced Search
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </template>

            <!-- OP Similarity Overlay -->
            <div v-show="displayedOverlay === 'opsimilar'">
              <h2 class="overlay-title">Visual OP Matching <v-icon size="28" color="primary">mdi-filmstrip</v-icon></h2>
              <p class="overlay-body">
                A vision-language model watches each anime opening and understands its visual themes, mood, and
                narrative. We compare these to find anime with similar-looking openings.
              </p>
              <div class="overlay-visual overlay-op-visual">
                <div class="overlay-op-pipeline">
                  <div class="overlay-op-step">
                    <div class="overlay-op-step-icon">
                      <v-icon size="20" color="primary">mdi-play-circle-outline</v-icon>
                    </div>
                    <span class="overlay-op-step-label">Ingest OP</span>
                  </div>
                  <v-icon size="16" color="primary" class="overlay-op-step-arrow">mdi-chevron-right</v-icon>
                  <div class="overlay-op-step">
                    <div class="overlay-op-step-icon">
                      <v-icon size="20" color="primary">mdi-eye-outline</v-icon>
                    </div>
                    <span class="overlay-op-step-label">Extract visuals</span>
                  </div>
                  <v-icon size="16" color="primary" class="overlay-op-step-arrow">mdi-chevron-right</v-icon>
                  <div class="overlay-op-step">
                    <div class="overlay-op-step-icon">
                      <v-icon size="20" color="primary">mdi-vector-radius</v-icon>
                    </div>
                    <span class="overlay-op-step-label">Match & rank</span>
                  </div>
                </div>
                <div class="overlay-op-match">
                  <div class="overlay-op-anime">
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx16498-C6FPmWm59CyP.jpg"
                      class="overlay-op-cover"
                      title="Attack on Titan"
                    />
                    <span class="overlay-op-name">Attack on Titan</span>
                    <span class="overlay-op-tag">OP1</span>
                  </div>
                  <div class="overlay-op-score">
                    <div class="overlay-op-score-num">98%</div>
                    <div class="overlay-op-score-label">match</div>
                  </div>
                  <div class="overlay-op-anime">
                    <img
                      src="https://s4.anilist.co/file/anilistcdn/media/anime/cover/medium/bx21196-2PfPfIDrxKki.jpg"
                      class="overlay-op-cover"
                      title="Kabaneri of the Iron Fortress"
                    />
                    <span class="overlay-op-name">Kabaneri of the Iron Fortress</span>
                    <span class="overlay-op-tag">OP1</span>
                  </div>
                </div>
                <div class="overlay-op-videos">
                  <div class="overlay-op-video">
                    <video
                      ref="opVideoLeft"
                      muted
                      loop
                      playsinline
                      preload="auto"
                      poster="/videos/ShingekiNoKyojin-OP1-480p.jpg"
                      class="overlay-op-video-el"
                    >
                      <source src="/videos/ShingekiNoKyojin-OP1-480p.webm" type="video/webm" />
                    </video>
                    <span class="overlay-op-video-label">AoT OP1</span>
                  </div>
                  <button class="overlay-op-play-btn" @click="toggleOpVideos">
                    <v-icon size="28" color="primary">{{ opVideosPlaying ? 'mdi-pause' : 'mdi-play' }}</v-icon>
                  </button>
                  <div class="overlay-op-video">
                    <video
                      ref="opVideoRight"
                      muted
                      loop
                      playsinline
                      preload="auto"
                      poster="/videos/KoutetsujouNoKabaneri-OP1-480p.jpg"
                      class="overlay-op-video-el"
                    >
                      <source src="/videos/KoutetsujouNoKabaneri-OP1-480p.webm" type="video/webm" />
                    </video>
                    <span class="overlay-op-video-label">Kabaneri OP1</span>
                  </div>
                </div>
              </div>
              <p class="overlay-subtext">
                Each anime page shows openings ranked by visual similarity. Switch between OP1, OP2, etc. to explore
                matches for each opening separately.
              </p>
              <v-btn
                color="primary"
                rounded="lg"
                class="overlay-cta"
                @click="navigateFromOverlay('/anime/16498#similar-ops')"
              >
                See similar OPs
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </div>

            <!-- Taste Profile Overlay -->
            <template v-if="displayedOverlay === 'taste'">
              <h2 class="overlay-title">Your Anime DNA <v-icon size="28" color="primary">mdi-heart</v-icon></h2>
              <p class="overlay-body">
                We analyze your favorites to find what connects them: recurring creators, thematic threads, and patterns
                you might not have noticed.
              </p>
              <div class="overlay-visual overlay-taste-visual">
                <div class="overlay-taste-flow">
                  <div class="overlay-taste-step">
                    <v-icon size="24" color="primary">mdi-heart</v-icon>
                    <span>Favorite shows</span>
                  </div>
                  <v-icon size="16" color="primary">mdi-chevron-right</v-icon>
                  <div class="overlay-taste-step">
                    <v-icon size="24" color="primary">mdi-lightbulb-on</v-icon>
                    <span>Discover patterns</span>
                  </div>
                  <v-icon size="16" color="primary">mdi-chevron-right</v-icon>
                  <div class="overlay-taste-step">
                    <v-icon size="24" color="primary">mdi-compass-outline</v-icon>
                    <span>Find what's next</span>
                  </div>
                </div>
              </div>
              <p class="overlay-subtext">
                The more you favorite, the richer your profile gets. Every pattern comes with evidence, so you can see
                exactly why it was found.
              </p>
              <v-btn color="primary" rounded="lg" class="overlay-cta" @click="navigateFromOverlay('/taste-profile')">
                Discover Your DNA
                <v-icon end>mdi-arrow-right</v-icon>
              </v-btn>
            </template>
          </div>
        </div>
      </transition>
    </v-main>

    <AppFooter />
  </v-app>
</template>

<script setup lang="ts">
import { ref, onMounted, onUnmounted, nextTick } from 'vue';
import { useRouter } from 'vue-router';
import { useDisplay } from 'vuetify';
import { useSettings } from '@/composables/useSettings';
import { api } from '@/utils/api';
import CollapsiblePanel from '@/components/CollapsiblePanel.vue';
import RadarChart from '@/components/RadarChart.vue';
import MiniTasteRing from '@/components/icons/MiniTasteRing.vue';
import MiniOpGridEye from '@/components/icons/MiniOpGridEye.vue';
import MiniSimRing from '@/components/icons/MiniSimRing.vue';

const router = useRouter();
const { mobile } = useDisplay();

// -- Mobile chip tap-to-highlight --
const highlightedChip = ref<string | null>(null);

// -- Overlay state --
const activeOverlay = ref<string | null>(null);
const displayedOverlay = ref<string | null>(null);
const showMoreFeatures = ref(false);

// -- OP video synced playback (leader/follower with rAF drift correction) --
const opVideoLeft = ref<HTMLVideoElement | null>(null);
const opVideoRight = ref<HTMLVideoElement | null>(null);
const opVideosPlaying = ref(false);
const SYNC_THRESHOLD = 0.1;
let syncRafId = 0;

function syncLoop() {
  const leader = opVideoLeft.value;
  const follower = opVideoRight.value;
  if (!leader || !follower || leader.paused || leader.ended) return;
  if (Math.abs(follower.currentTime - leader.currentTime) > SYNC_THRESHOLD) {
    follower.currentTime = leader.currentTime;
  }
  syncRafId = requestAnimationFrame(syncLoop);
}

function pauseOpVideos() {
  cancelAnimationFrame(syncRafId);
  opVideoLeft.value?.pause();
  opVideoRight.value?.pause();
  opVideosPlaying.value = false;
}

function toggleOpVideos() {
  const leader = opVideoLeft.value;
  const follower = opVideoRight.value;
  if (!leader || !follower) return;
  if (opVideosPlaying.value) {
    pauseOpVideos();
    return;
  }
  leader.play().catch(() => {});
  follower.play().catch(() => {});
  syncRafId = requestAnimationFrame(syncLoop);
  opVideosPlaying.value = true;
}

function handleChipClick(genre: string) {
  if (!mobile.value) {
    router.push({ path: '/home', query: { genres: genre } });
    return;
  }
  if (highlightedChip.value === genre) {
    router.push({ path: '/home', query: { genres: genre } });
    highlightedChip.value = null;
  } else {
    highlightedChip.value = genre;
  }
}
const graphCanvas = ref<HTMLCanvasElement | null>(null);

function drawGraph() {
  const canvas = graphCanvas.value;
  if (!canvas) return;
  const parent = canvas.parentElement;
  if (!parent) return;

  const dpr = window.devicePixelRatio || 1;
  const w = parent.clientWidth;
  const h = parent.clientHeight;
  canvas.width = w * dpr;
  canvas.height = h * dpr;
  canvas.style.width = w + 'px';
  canvas.style.height = h + 'px';

  const ctx = canvas.getContext('2d');
  if (!ctx) return;
  ctx.scale(dpr, dpr);

  // Seed-based random for consistency
  let seed = 42;
  const rand = () => {
    seed = (seed * 16807 + 0) % 2147483647;
    return seed / 2147483647;
  };

  // Generate nodes in a grid with jitter
  const spacing = 120;
  const cols = Math.ceil(w / spacing) + 2;
  const rows = Math.ceil(h / spacing) + 2;
  const nodes: { x: number; y: number }[] = [];

  for (let row = 0; row < rows; row++) {
    for (let col = 0; col < cols; col++) {
      const x = col * spacing - spacing / 2 + (rand() - 0.5) * spacing * 0.7;
      const y = row * spacing - spacing / 2 + (rand() - 0.5) * spacing * 0.7;
      nodes.push({ x, y });
    }
  }

  // Connect nearby nodes (graph edges)
  const maxDist = spacing * 1.6;
  const edges: [number, number][] = [];
  for (let i = 0; i < nodes.length; i++) {
    let connections = 0;
    for (let j = i + 1; j < nodes.length; j++) {
      const dx = nodes[i].x - nodes[j].x;
      const dy = nodes[i].y - nodes[j].y;
      const dist = Math.sqrt(dx * dx + dy * dy);
      if (dist < maxDist && rand() > 0.4) {
        edges.push([i, j]);
        connections++;
        if (connections >= 3) break;
      }
    }
  }

  // Draw edges
  ctx.strokeStyle = 'rgba(var(--color-primary-rgb), 0.12)';
  // Fallback: parse computed style for the color
  const cs = getComputedStyle(document.documentElement);
  const primaryRgb = cs.getPropertyValue('--color-primary-rgb').trim();
  ctx.strokeStyle = `rgba(${primaryRgb}, 0.12)`;
  ctx.lineWidth = 1;

  for (const [a, b] of edges) {
    ctx.beginPath();
    ctx.moveTo(nodes[a].x, nodes[a].y);
    ctx.lineTo(nodes[b].x, nodes[b].y);
    ctx.stroke();
  }

  // Draw nodes
  ctx.fillStyle = `rgba(${primaryRgb}, 0.18)`;
  for (const node of nodes) {
    ctx.beginPath();
    ctx.arc(node.x, node.y, 2.5 + rand() * 2, 0, Math.PI * 2);
    ctx.fill();
  }
}
const { includeAdult } = useSettings();

const overlayPrefetchTargets: Record<string, { animeIds?: number[]; routes?: string[] }> = {
  staff: { animeIds: [1] },
  radar: { animeIds: [1] },
  similarity: { animeIds: [21827] },
  opsimilar: { animeIds: [16498] },
  filter: { routes: ['/home'] },
  taste: { routes: ['/taste-profile'] },
};

function prefetchForOverlay(card: string) {
  const target = overlayPrefetchTargets[card];
  if (!target) return;
  const swallow = () => {};
  if (target.animeIds) {
    for (const id of target.animeIds) {
      void api(`/anime/${id}`).catch(swallow);
      void api(`/graph/${id}`).catch(swallow);
      void api(`/anime/${id}/relations`).catch(swallow);
    }
    void import('@/pages/anime/[id].vue').catch(swallow);
  }
  if (target.routes) {
    for (const route of target.routes) {
      if (route === '/home') void import('@/pages/home.vue').catch(swallow);
      if (route === '/taste-profile') void import('@/pages/taste-profile.vue').catch(swallow);
    }
  }
}

const openOverlay = (card: string) => {
  activeOverlay.value = card;
  displayedOverlay.value = card;
  document.body.style.overflow = 'hidden';
  prefetchForOverlay(card);
};

function closeOverlay() {
  pauseOpVideos();
  if (opVideoLeft.value) opVideoLeft.value.currentTime = 0;
  if (opVideoRight.value) opVideoRight.value.currentTime = 0;
  activeOverlay.value = null;
  document.body.style.overflow = '';
}

async function navigateFromOverlay(target: string) {
  closeOverlay();
  await nextTick();
  await router.push(target);
}

const onKeydown = (e: KeyboardEvent) => {
  if (e.key === 'Escape') closeOverlay();
};

// -- Radar chart data --
const cowboyBebopAxes = [
  { name: 'Nuanced - Generic', value: 0.845 },
  { name: 'Deep - Shallow', value: 0.284 },
  { name: 'Nihilistic - Optimistic', value: 0.699 },
  { name: 'Gritty - Polished', value: 0.309 },
  { name: 'Sarcastic - Earnest', value: 0.642 },
  { name: 'Subtle - Overt', value: 0.499 },
  { name: 'Edgy - Cute', value: 0.721 },
];

// -- Navigation --

const handleSearch = (query: string) => {
  router.push({
    path: '/home',
    query: {
      q: query,
      includeAdult: includeAdult.value ? 'true' : undefined,
    },
  });
};

const scrollToTop = () => window.scrollTo({ top: 0, behavior: 'smooth' });

const pageSearchBar = ref<{ focus: () => void } | null>(null);
const toastSearchEl = ref<HTMLElement | null>(null);

const focusPageSearch = () => {
  toastSearchEl.value?.scrollIntoView({ behavior: 'smooth', block: 'center' });
  // Wait for smooth-scroll to settle before focusing so the page doesn't jump again
  setTimeout(() => pageSearchBar.value?.focus(), 350);
};

// -- Lifecycle --

onMounted(() => {
  document.title = 'Anigraph - Discover Anime Connections';
  document.addEventListener('keydown', onKeydown);
  nextTick(() => drawGraph());
  window.addEventListener('resize', drawGraph);
});

onUnmounted(() => {
  document.removeEventListener('keydown', onKeydown);
  window.removeEventListener('resize', drawGraph);
  cancelAnimationFrame(syncRafId);
  document.body.style.overflow = '';
});
</script>

<style scoped>
.main-page {
  background-color: var(--color-bg);
  min-height: 100dvh;
  display: flex;
  flex-direction: column;
  align-items: center;
  padding-left: 24px;
  padding-right: 24px;
  position: relative;
}

.bg-graph-canvas {
  position: absolute;
  inset: 0;
  pointer-events: none;
  z-index: 0;
}

.landing-container {
  max-width: 860px;
  width: 100%;
  display: flex;
  flex-direction: column;
  align-items: center;
  position: relative;
  z-index: 1;
  margin-top: 56px;
}

/* Toast slice container */
.toast-slice {
  width: 100%;
  max-width: 780px;
  border-radius: 32px 32px 24px 24px;
  padding: 32px 28px 28px;
  display: flex;
  flex-direction: column;
  gap: 20px;
  position: relative;
  isolation: isolate;
  overflow: visible;
}

.toast-slice::before {
  content: '';
  position: absolute;
  inset: 0;
  border-radius: inherit;
  background:
    radial-gradient(ellipse at 30% 20%, rgba(var(--color-primary-rgb), 0.06) 0%, transparent 50%),
    radial-gradient(ellipse at 70% 80%, rgba(var(--color-primary-rgb), 0.04) 0%, transparent 50%),
    linear-gradient(180deg, rgba(var(--color-surface-rgb), 0.78) 0%, rgba(var(--color-surface-rgb), 0.72) 100%);
  border: 1.5px solid rgba(var(--color-primary-rgb), 0.12);
  box-shadow:
    0 2px 12px rgba(0, 0, 0, 0.04),
    0 8px 32px rgba(0, 0, 0, 0.06),
    inset 0 1px 0 rgba(255, 255, 255, 0.08);
  pointer-events: none;
  z-index: -1;
}

.toast-hero {
  max-width: 620px;
  margin: 0 auto;
  text-align: center;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.toast-kicker {
  display: inline-block;
  margin: 0 auto;
  font-size: 0.68rem;
  font-weight: 700;
  letter-spacing: 0.14em;
  text-transform: uppercase;
  color: rgba(var(--color-text-rgb), 0.62);
  background: rgba(var(--color-text-rgb), 0.06);
  padding: 4px 14px;
  border-radius: 100px;
}

.toast-heading {
  margin: 0;
  font-size: clamp(2rem, 4vw, 3.5rem);
  line-height: 0.98;
  letter-spacing: -0.045em;
  font-weight: 800;
  color: rgba(var(--color-text-rgb), 0.92);
  text-wrap: balance;
}

.toast-subline {
  margin: 0;
  font-size: 1rem;
  line-height: 1.6;
  color: rgba(var(--color-text-rgb), 0.66);
  text-wrap: balance;
}

.toast-search {
  width: 100%;
  max-width: 560px;
  margin: 0 auto;
}

.toast-search :deep(.floating-search-input) {
  position: static !important;
  transform: none !important;
  width: 100% !important;
  max-width: none !important;
}

.features-grid {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 14px;
  padding: 16px;
  margin: -16px;
}

.features-more-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin: 0 auto;
  padding: 7px 18px;
  border: 1px solid rgba(var(--color-text-rgb), 0.14);
  border-radius: 100px;
  background: rgba(var(--color-surface-rgb), 0.56);
  font-size: 0.72rem;
  font-weight: 700;
  letter-spacing: 0.1em;
  text-transform: uppercase;
  color: rgba(var(--color-text-rgb), 0.54);
  cursor: pointer;
  transition:
    color 0.2s,
    background 0.2s,
    border-color 0.2s;
}

.features-more-toggle:hover {
  color: rgba(var(--color-text-rgb), 0.62);
  background: rgba(var(--color-text-rgb), 0.05);
  border-color: rgba(var(--color-text-rgb), 0.2);
}

.features-more-icon {
  transition: transform 0.3s cubic-bezier(0.4, 0, 0.2, 1);
}

.features-more-icon--open {
  transform: rotate(180deg);
}

.features-more-content {
  overflow: visible;
}

.features-more-content .features-grid--secondary {
  opacity: 0.96;
}

/* Expand transition handled by JS hooks */

.feature-card {
  background: rgba(var(--color-surface-rgb), 0.62);
  border-radius: var(--radius-lg);
  padding: 18px 16px 16px;
  cursor: pointer;
  border: 1px solid rgba(var(--color-primary-rgb), 0.08);
  transition: all 0.25s cubic-bezier(0.4, 0, 0.2, 1);
  display: flex;
  flex-direction: column;
  align-items: center;
  text-align: center;
  gap: 10px;
  position: relative;
  z-index: 0;
}

.feature-card:hover {
  background: rgba(var(--color-surface-rgb), 0.84);
  border-color: rgba(var(--color-primary-rgb), 0.22);
  transform: translateY(-3px);
  z-index: 2;
  box-shadow:
    var(--shadow-md),
    0 0 20px rgba(var(--color-primary-rgb), 0.08);
}

.feature-visual {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100px;
}

.feature-info {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.feature-title {
  font-size: 0.9rem;
  font-weight: 700;
  color: var(--color-text);
  letter-spacing: -0.01em;
  line-height: 1.3;
}

.feature-desc {
  font-size: 0.74rem;
  color: rgba(var(--color-text-rgb), 0.64);
  line-height: 1.45;
  margin: 0;
}

/* Card 1: Mini Staff Graph */
.mini-graph {
  display: flex;
  align-items: center;
  gap: 8px;
}

.mini-cover {
  width: 44px;
  height: 62px;
  object-fit: cover;
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-sm);
  transition: transform 0.3s ease;
}

.feature-card:hover .mini-cover {
  transform: scale(1.05);
}

.mini-edge {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 3px;
  flex: 1;
  min-width: 0;
}

.mini-edge-line {
  width: 100%;
  height: 1.5px;
  background: linear-gradient(90deg, var(--color-primary), var(--color-primary-strong));
  border-radius: 1px;
  opacity: 0.5;
}

.mini-edge-label {
  font-size: 0.6rem;
  font-weight: 600;
  color: var(--color-primary);
  white-space: nowrap;
}

/* Card 3: Mini Similarity */
.mini-sim {
  display: flex;
  align-items: center;
  gap: 6px;
}

.mini-sim-score {
  position: relative;
  width: 40px;
  height: 40px;
  flex-shrink: 0;
}

.mini-ring-svg {
  width: 100%;
  height: 100%;
}

.mini-pct {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 0.65rem;
  font-weight: 700;
  color: var(--color-primary);
}

/* Card 4: Mini Filters */
.mini-filters {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
}

.mini-stat {
  font-size: 1.3rem;
  font-weight: 700;
  color: var(--color-primary);
  letter-spacing: -0.02em;
  line-height: 1;
}

.mini-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  justify-content: center;
}

.mini-chip {
  padding: 2px 8px;
  border-radius: 10px;
  font-size: 0.6rem;
  font-weight: 500;
  background: var(--color-primary-muted);
  border: 1px solid var(--color-primary-strong);
  color: var(--color-text);
  cursor: pointer;
  transition: all 0.2s ease;
}

.mini-chip:hover {
  background: var(--color-primary-strong);
  transform: translateY(-1px);
}

.mini-chip--highlighted {
  background: var(--color-primary-strong);
  transform: translateY(-1px);
}

/* Card 5: Mini OP Similarity */
.mini-op {
  display: flex;
  align-items: center;
  justify-content: center;
}

.mini-op-grid-eye {
  width: 110px;
  height: auto;
}

/* Card 6: Taste Profile */
.mini-taste {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  width: 72px;
  height: 72px;
}

.mini-taste-ring {
  width: 72px;
  height: 72px;
}

.mini-taste-heart {
  position: absolute;
  inset: 0;
  margin: auto;
}

/* ============ OVERLAY ============ */
.feature-overlay {
  position: fixed;
  inset: 0;
  z-index: 2000;
  background: rgba(0, 0, 0, 0.6);
  backdrop-filter: blur(4px);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  overflow-y: auto;
  overscroll-behavior: contain;
  -webkit-overflow-scrolling: touch;
}

.overlay-card {
  background: var(--color-bg);
  border-radius: var(--radius-xl);
  padding: 40px 44px;
  max-width: 580px;
  width: 100%;
  margin: auto;
  flex-shrink: 0;
  max-height: 85vh;
  overflow-y: auto;
  overscroll-behavior: contain;
  -webkit-overflow-scrolling: touch;
  position: relative;
  box-shadow: 0 24px 80px rgba(0, 0, 0, 0.3);
  border: 1px solid var(--color-primary-border);
}

.overlay-close {
  position: absolute;
  top: 16px;
  right: 16px;
  background: none;
  border: none;
  cursor: pointer;
  color: rgba(var(--color-text-rgb), 0.5);
  padding: 4px;
  border-radius: 50%;
  transition: all 0.2s ease;
}

.overlay-close:hover {
  color: var(--color-text);
  background: rgba(var(--color-text-rgb), 0.08);
}

.overlay-title {
  font-size: 1.5rem;
  font-weight: 700;
  color: var(--color-text);
  margin-bottom: 12px;
  letter-spacing: -0.02em;
  display: flex;
  align-items: center;
  gap: 8px;
}

.overlay-body {
  font-size: 0.95rem;
  color: rgba(var(--color-text-rgb), 0.75);
  line-height: 1.65;
  margin-bottom: 24px;
}

.overlay-visual {
  margin-bottom: 20px;
}

.overlay-subtext {
  font-size: 0.85rem;
  color: rgba(var(--color-text-rgb), 0.6);
  line-height: 1.6;
  margin-bottom: 24px;
}

.overlay-cta {
  width: 100%;
  max-width: 100%;
  font-weight: 600;
  font-size: 0.95rem;
  letter-spacing: 0.01em;
  height: 48px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* Staff overlay */
.overlay-cover {
  width: 60px;
  height: 84px;
  object-fit: cover;
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-sm);
  flex-shrink: 0;
}

.overlay-staff-pair {
  display: flex;
  align-items: center;
  gap: 16px;
}

.overlay-staff-lines {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.staff-line {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 12px;
  background: rgba(var(--color-primary-rgb), 0.06);
  border-radius: var(--radius-md);
  border-left: 3px solid var(--color-primary);
  overflow: hidden;
}

.staff-role {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--color-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.staff-name {
  font-size: 0.75rem;
  color: rgba(var(--color-text-rgb), 0.7);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  flex-shrink: 1;
}

/* Radar overlay */
.overlay-radar-visual {
  text-align: center;
}

.overlay-radar-caption {
  font-size: 0.8rem;
  color: rgba(var(--color-text-rgb), 0.5);
  margin-top: 8px;
  font-style: italic;
}

/* Similarity overlay */
.overlay-sim-examples {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.overlay-sim-row {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px;
  background: rgba(var(--color-surface-rgb), 0.5);
  border-radius: var(--radius-lg);
}

.overlay-sim-cover {
  width: 44px;
  height: 62px;
  object-fit: cover;
  border-radius: var(--radius-md);
  flex-shrink: 0;
}

.overlay-sim-info {
  flex: 1;
  min-width: 0;
}

.overlay-sim-info--right {
  text-align: right;
}

.overlay-sim-name {
  font-size: 0.8rem;
  font-weight: 600;
  color: var(--color-text);
  display: block;
  margin-bottom: 4px;
  line-height: 1.2;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.overlay-sim-bar-track {
  height: 4px;
  background: var(--color-primary-faint);
  border-radius: 2px;
  overflow: hidden;
}

.overlay-sim-bar-fill {
  height: 100%;
  background: var(--color-primary);
  border-radius: 2px;
}

.overlay-sim-pct {
  font-size: 1.1rem;
  font-weight: 700;
  color: var(--color-primary);
  flex-shrink: 0;
  min-width: 40px;
  text-align: center;
}

/* OP Similarity overlay */
.overlay-op-pipeline {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  margin-bottom: 20px;
  padding: 12px 0;
}

.overlay-op-step {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.overlay-op-step-icon {
  width: 40px;
  height: 40px;
  border-radius: 50%;
  background: rgba(var(--color-primary-rgb), 0.1);
  display: flex;
  align-items: center;
  justify-content: center;
}

.overlay-op-step-label {
  font-size: 0.65rem;
  font-weight: 500;
  color: rgba(var(--color-text-rgb), 0.6);
  white-space: nowrap;
}

.overlay-op-step-arrow {
  margin-top: -18px;
  opacity: 0.4;
}

.overlay-op-match {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 16px;
  padding: 20px 12px;
  background: rgba(var(--color-surface-rgb), 0.5);
  border-radius: var(--radius-lg);
}

.overlay-op-anime {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  max-width: 130px;
  text-align: center;
}

.overlay-op-cover {
  width: 80px;
  height: 110px;
  object-fit: cover;
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-md);
}

.overlay-op-name {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--color-text);
  line-height: 1.2;
  word-wrap: break-word;
}

.overlay-op-score {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
}

.overlay-op-score-num {
  font-size: 1.5rem;
  font-weight: 700;
  color: var(--color-primary);
}

.overlay-op-score-label {
  font-size: 0.6rem;
  font-weight: 500;
  color: rgba(var(--color-text-rgb), 0.4);
  text-transform: uppercase;
  letter-spacing: 0.05em;
}

.overlay-op-tag {
  font-size: 0.65rem;
  font-weight: 600;
  color: var(--color-primary);
  background: rgba(var(--color-primary-rgb), 0.1);
  padding: 2px 8px;
  border-radius: 8px;
  width: fit-content;
}

.overlay-op-arrow {
  flex-shrink: 0;
}

.overlay-op-videos {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: 16px;
}

.overlay-op-play-btn {
  flex-shrink: 0;
  width: 44px;
  height: 44px;
  border-radius: 50%;
  border: 2px solid var(--color-primary);
  background: rgba(var(--color-primary-rgb), 0.08);
  cursor: pointer;
  display: flex;
  align-items: center;
  justify-content: center;
  transition: background 0.2s;
}

.overlay-op-play-btn:hover {
  background: rgba(var(--color-primary-rgb), 0.18);
}

.overlay-op-video {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  overflow: hidden;
}

.overlay-op-video-el {
  display: block;
  width: 100%;
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-md);
}

.overlay-op-video-label {
  font-size: 0.7rem;
  font-weight: 600;
  color: rgba(var(--color-text-rgb), 0.6);
}

.overlay-op-matches {
  flex: 1;
  min-width: 0;
}

.overlay-op-matches-label {
  font-size: 0.7rem;
  font-weight: 500;
  color: rgba(var(--color-text-rgb), 0.5);
  display: block;
  margin-bottom: 8px;
}

.overlay-op-match-row {
  display: flex;
  gap: 6px;
  overflow-x: auto;
}

.overlay-op-match-cover {
  width: 36px;
  height: 50px;
  object-fit: cover;
  border-radius: var(--radius-sm);
  box-shadow: var(--shadow-sm);
}

/* Filter overlay */
.overlay-filter-grid {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.overlay-filter-group {
  text-align: left;
}

.overlay-filter-label {
  font-size: 0.75rem;
  font-weight: 600;
  color: rgba(var(--color-text-rgb), 0.5);
  text-transform: uppercase;
  letter-spacing: 0.05em;
  margin-bottom: 8px;
  display: block;
}

.overlay-filter-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.overlay-fchip {
  padding: 6px 16px;
  border-radius: 16px;
  font-size: 0.85rem;
  font-weight: 500;
  background: var(--color-primary-muted);
  border: 1px solid var(--color-primary-strong);
  color: var(--color-text);
}

.overlay-fchip--outline {
  background: transparent;
  border: 1px solid rgba(var(--color-text-rgb), 0.2);
}

/* Taste Profile overlay */
.overlay-taste-flow {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 16px 0;
}

.overlay-taste-step {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  font-size: 0.7rem;
  font-weight: 500;
  color: rgba(var(--color-text-rgb), 0.6);
}

/* Overlay transition */
.overlay-fade-enter-active {
  transition: opacity 0.2s ease;
}
.overlay-fade-leave-active {
  transition: opacity 0.15s ease;
}
.overlay-fade-enter-from,
.overlay-fade-leave-to {
  opacity: 0;
}

.overlay-fade-enter-active .overlay-card {
  transition: transform 0.2s cubic-bezier(0.4, 0, 0.2, 1);
}
.overlay-fade-enter-from .overlay-card {
  transform: translateY(12px);
}

/* Responsive */
@media (max-width: 768px) {
  .features-grid {
    grid-template-columns: repeat(2, 1fr);
  }

  .toast-slice {
    border-radius: 24px 24px 20px 20px;
    padding: 24px 20px 20px;
  }

  .toast-heading {
    font-size: clamp(1.85rem, 7vw, 3rem);
  }
}

@media (max-width: 600px) {
  .main-page {
    padding-left: 12px;
    padding-right: 12px;
  }

  .landing-container {
    margin-top: 16px;
  }

  .toast-slice {
    border-radius: 20px 20px 16px 16px;
    padding: 20px 14px 16px;
    gap: 16px;
  }

  .toast-kicker {
    font-size: 0.62rem;
    letter-spacing: 0.1em;
    padding: 3px 12px;
  }

  .toast-heading {
    font-size: 2rem;
  }

  .toast-subline {
    font-size: 0.92rem;
  }

  .features-grid {
    grid-template-columns: repeat(2, 1fr);
    gap: 8px;
    padding: 12px;
    margin: -12px;
  }

  .feature-card {
    padding: 12px 10px 10px;
  }

  .overlay-card {
    padding: 28px 24px;
    max-height: 90vh;
  }

  .overlay-title {
    font-size: 1.25rem;
  }

  .overlay-staff-pair {
    flex-wrap: nowrap;
  }

  .overlay-sim-row {
    gap: 8px;
  }

  .overlay-sim-cover {
    width: 36px;
    height: 50px;
  }

  .overlay-sim-pct {
    font-size: 0.9rem;
    min-width: 32px;
  }
}

@media (max-width: 520px) {
  .features-grid {
    grid-template-columns: 1fr;
  }
}
</style>
