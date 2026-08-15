<template>
  <!-- prettier-ignore -->
  <div class="anime-hero">
    <div class="hero-shell">
      <div class="hero-aside">
        <div ref="heroCoverRef" class="hero-cover" @click="onCoverTap">
          <v-img
            :src="coverSrc"
            aspect-ratio="0.7"
            cover
            class="hero-cover-img"
          />
          <div class="action-buttons-bubble" :class="{ 'mobile-visible': mobileButtonsVisible && !coverExpanded }" @click.stop>
            <v-btn
              icon
              class="favorite-bubble-btn"
              :class="{ favorited: isFavorited }"
              size="default"
              variant="flat"
              @click="$emit('toggle-favorite')"
            >
              <v-icon size="22" color="white">
                {{ isFavorited ? 'mdi-heart' : 'mdi-heart-outline' }}
              </v-icon>
            </v-btn>
            <div class="button-divider"></div>
            <ListButton :anime-id="anime.anilistId" bubble-mode size="default" />
          </div>
        </div>
      </div>

      <div class="hero-card">
        <div class="hero-info">
          <h1 class="text-h4 font-weight-bold mb-2">{{ anime.title }}</h1>
          <h2 v-if="anime.titleEnglish && anime.titleEnglish !== anime.title" class="text-subtitle-1 text-medium-emphasis mb-3">
            {{ anime.titleEnglish }}
          </h2>

          <p v-if="namedStudios.length > 0" class="hero-studio-line text-body-2 mb-3">
            <span class="hero-studio-label">Studio:</span>
            <RouterLink
              :to="`/studio/${encodeURIComponent(namedStudios[0]?.name || '')}`"
              class="hero-studio-name"
              @mouseenter.once="prefetchRoute(`/studio/${encodeURIComponent(namedStudios[0]?.name || '')}`)"
              @focus.once.capture="prefetchRoute(`/studio/${encodeURIComponent(namedStudios[0]?.name || '')}`)"
            >
              {{ namedStudios[0]?.name }}
            </RouterLink>
          </p>

          <div class="hero-meta-row mb-3">
            <v-chip v-if="anime.averageScore" color="primary" size="small">
              <v-icon start>mdi-star</v-icon>
              {{ anime.averageScore }}
            </v-chip>
            <v-chip v-if="anime.format" size="small">
              {{ formatAnimeFormat(anime.format) }}
            </v-chip>
            <v-chip v-if="anime.seasonYear" size="small">
              {{ formatSeasonYear(anime.season, anime.seasonYear) }}
            </v-chip>
          </div>

          <div v-if="anime.description" class="hero-description mb-3">
            <div
              ref="descriptionRef"
              class="description-text text-body-2 text-medium-emphasis"
              :class="{ 'description-clamped': !descriptionExpanded }"
              v-html="sanitizedDescription"
            ></div>
            <button
              v-if="descriptionOverflows"
              class="description-toggle text-caption text-primary"
              @click="descriptionExpanded = !descriptionExpanded"
            >
              {{ descriptionExpanded ? 'Show less' : 'Show more' }}
            </button>
          </div>

          <div class="hero-actions mb-2">
            <v-btn
              v-if="trailerEmbedUrl"
              class="hero-btn hero-btn--trailer"
              color="primary"
              variant="flat"
              @click="trailerOpen = true"
            >
              <v-icon start size="18">mdi-play-circle</v-icon>
              Watch trailer
            </v-btn>
            <v-menu v-if="similarByOptions.length > 0" location="bottom start" offset="8">
              <template #activator="{ props: menuProps }">
                <button
                  type="button"
                  class="hero-similar-trigger"
                  v-bind="menuProps"
                >
                  <span>Similar by ({{ similarByOptions.length }})</span>
                  <v-icon size="18">mdi-chevron-down</v-icon>
                </button>
              </template>

              <div class="hero-similar-menu">
                <button
                  v-for="option in similarByOptions"
                  :key="option.id"
                  type="button"
                  class="hero-similar-option"
                  @click="$emit('open-similar-view', option.id)"
                >
                  <span>{{ option.label }}</span>
                  <v-icon size="16">mdi-arrow-right</v-icon>
                </button>
              </div>
            </v-menu>
            <v-btn
              class="hero-btn hero-btn--secondary"
              :to="{ path: '/compare', query: { ids: String(anime.anilistId) } }"
            >
              <v-icon start size="18">mdi-scale-balance</v-icon>
              Compare
            </v-btn>
            <v-btn
              v-if="hasStudioContext"
              class="hero-btn hero-btn--secondary"
              @click="$emit('open-similar-view', 'studio-context')"
            >
              <v-icon start size="18">mdi-chart-box-outline</v-icon>
              Studio
            </v-btn>
          </div>
        </div>
      </div>

      <div v-if="hasExpandedDetails" class="hero-details-shell">
        <button
          class="hero-details-toggle"
          type="button"
          @click="detailsExpanded = !detailsExpanded"
        >
          <span>More details</span>
          <v-icon size="18" :class="{ 'hero-details-toggle__icon--open': detailsExpanded }">mdi-chevron-down</v-icon>
        </button>

        <CollapsiblePanel :open="detailsExpanded">
          <div class="hero-details-panel">
            <div v-if="detailFacts.length > 0" class="hero-details-facts">
              <div
                v-for="fact in detailFacts"
                :key="fact.label"
                class="hero-detail-fact"
              >
                <span class="hero-detail-fact__label">{{ fact.label }}</span>
                <span class="hero-detail-fact__value">{{ fact.value }}</span>
              </div>
            </div>

            <div v-if="toneSummary.length > 0" id="descriptive-profile" class="hero-detail-block">
              <div class="hero-detail-heading-row">
                <p class="hero-detail-heading mb-0">
                  {{ toneGraphMode ? 'Descriptor map' : 'Often described as' }}
                </p>
                <button
                  v-if="radarAxesForChart.length >= 3"
                  type="button"
                  class="hero-mode-toggle"
                  @click="toneGraphMode = !toneGraphMode"
                >
                  {{ toneGraphMode ? 'Text' : 'Graph' }}
                </button>
              </div>
              <template v-if="!toneGraphMode">
                <div class="hero-chip-row hero-chip-row--themes">
                  <span
                    v-for="item in visibleTone"
                    :key="item"
                    class="hero-detail-chip hero-detail-chip--tone"
                  >
                    {{ item }}
                  </span>
                  <button
                    v-if="toneSummary.length > defaultToneCount"
                    type="button"
                    class="hero-inline-caret hero-inline-caret--inline"
                    :aria-label="toneExpanded ? 'Show fewer tone descriptors' : 'Show all tone descriptors'"
                    @click="toneExpanded = !toneExpanded"
                  >
                    <v-icon size="18" :class="{ 'hero-inline-caret__icon--open': toneExpanded }">mdi-chevron-down</v-icon>
                  </button>
                </div>
                <div v-if="toneExpanded && extraTone.length > 0" class="hero-chip-row hero-chip-row--extra">
                  <span
                    v-for="item in extraTone"
                    :key="item"
                    class="hero-detail-chip hero-detail-chip--tone"
                  >
                    {{ item }}
                  </span>
                </div>
              </template>
              <div v-else class="hero-radar-shell">
                <RadarChart
                  :axes="radarAxesForChart"
                  max-width="560px"
                  :max-radius="152"
                  :label-offset="18"
                  label-size="13px"
                  negative-label-size="12px"
                  :dot-radius="3.5"
                />
              </div>
            </div>

            <div v-if="topGenres.length > 0" class="hero-detail-block">
              <p class="hero-detail-heading">Genres</p>
              <div class="hero-chip-row hero-chip-row--themes">
                <span
                  v-for="genre in visibleGenres"
                  :key="genre"
                  class="hero-detail-chip"
                >
                  {{ genre }}
                </span>
                <button
                  v-if="topGenres.length > defaultTagCount"
                  type="button"
                  class="hero-inline-caret hero-inline-caret--inline"
                  :aria-label="genresExpanded ? 'Show fewer genres' : 'Show all genres'"
                  @click="genresExpanded = !genresExpanded"
                >
                  <v-icon size="18" :class="{ 'hero-inline-caret__icon--open': genresExpanded }">mdi-chevron-down</v-icon>
                </button>
              </div>
              <div v-if="genresExpanded && extraGenres.length > 0" class="hero-chip-row hero-chip-row--extra">
                <span
                  v-for="genre in extraGenres"
                  :key="genre"
                  class="hero-detail-chip"
                >
                  {{ genre }}
                </span>
              </div>
            </div>

            <div v-if="topTags.length > 0" class="hero-detail-block">
              <p class="hero-detail-heading">Themes</p>
              <div class="hero-chip-row hero-chip-row--themes">
                <span
                  v-for="tag in visibleTags"
                  :key="tag"
                  class="hero-detail-chip"
                >
                  {{ tag }}
                </span>
                <button
                  v-if="topTags.length > defaultTagCount"
                  type="button"
                  class="hero-inline-caret hero-inline-caret--inline"
                  :aria-label="tagsExpanded ? 'Show fewer themes' : 'Show all themes'"
                  @click="tagsExpanded = !tagsExpanded"
                >
                  <v-icon size="18" :class="{ 'hero-inline-caret__icon--open': tagsExpanded }">mdi-chevron-down</v-icon>
                </button>
              </div>
              <div v-if="tagsExpanded && extraTags.length > 0" class="hero-chip-row hero-chip-row--extra">
                <span
                  v-for="tag in extraTags"
                  :key="tag"
                  class="hero-detail-chip"
                >
                  {{ tag }}
                </span>
              </div>
            </div>

              <div v-if="anime.wikipediaProductionHtml" class="hero-detail-block hero-detail-block--notes">
                <button
                  type="button"
                  class="hero-subsection-toggle"
                  @click="notesExpanded = !notesExpanded"
                >
                  <span>Production notes</span>
                  <v-icon size="18" :class="{ 'hero-inline-caret__icon--open': notesExpanded }">mdi-chevron-down</v-icon>
                </button>
                <CollapsiblePanel :open="notesExpanded">
                  <div class="hero-notes-panel">
                    <ProductionNotes
                      :html="anime.wikipediaProductionHtml"
                      :wikipedia-url="anime.wikipediaEn"
                      inline
                      disable-collapse
                    />
                  </div>
                </CollapsiblePanel>
              </div>

              <div v-if="sourceLinks.length > 0" class="hero-detail-block hero-detail-block--notes">
                <button
                  type="button"
                  class="hero-subsection-toggle"
                  @click="sourcesExpanded = !sourcesExpanded"
                >
                  <span>Sources</span>
                  <v-icon size="18" :class="{ 'hero-inline-caret__icon--open': sourcesExpanded }">mdi-chevron-down</v-icon>
                </button>
                <CollapsiblePanel :open="sourcesExpanded">
                  <div class="hero-sources-panel">
                    <a
                      v-for="link in sourceLinks"
                      :key="`${link.label}-${link.url}`"
                      :href="link.url"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="hero-source-link"
                    >
                      <span>{{ link.label }}</span>
                      <v-icon size="16">mdi-open-in-new</v-icon>
                    </a>
                  </div>
                </CollapsiblePanel>
              </div>

          </div>
        </CollapsiblePanel>
      </div>
    </div>

    <!-- Cover lightbox -->
    <!-- Cover lightbox (always in DOM so img stays decoded) -->
    <div
      class="cover-overlay"
      :class="{ 'cover-overlay--visible': coverOverlayVisible, 'cover-overlay--open': coverOverlayOpen }"
      @click="closeCover"
      @transitionend="onCoverTransitionEnd"
    >
      <v-btn icon class="cover-overlay-close" variant="flat" @click.stop="closeCover">
        <v-icon>mdi-close</v-icon>
      </v-btn>
      <img :src="coverSrc" class="cover-overlay-img" draggable="false" @click.stop />
    </div>

    <!-- Trailer modal -->
    <div
      v-if="trailerOpen"
      class="trailer-overlay"
      @click="trailerOpen = false"
    >
      <v-btn
        ref="trailerCloseBtnRef"
        icon
        class="trailer-overlay-close"
        variant="flat"
        @click.stop="trailerOpen = false"
      >
        <v-icon>mdi-close</v-icon>
      </v-btn>
      <div class="trailer-modal-content" @click.stop>
        <div class="trailer-frame-wrap">
          <div
            v-if="props.anime.trailer_id && props.anime.trailer_site === 'youtube'"
            ref="trailerPlayerRef"
            data-plyr-provider="youtube"
            :data-plyr-embed-id="props.anime.trailer_id"
          ></div>
          <iframe
            v-else-if="trailerEmbedUrl"
            :src="trailerEmbedUrl"
            class="trailer-iframe"
            title="Trailer"
            frameborder="0"
            allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture"
            allowfullscreen
          ></iframe>
        </div>
        <a
          v-if="trailerExternalUrl"
          :href="trailerExternalUrl"
          target="_blank"
          rel="noopener noreferrer"
          class="trailer-external-link"
        >
          <v-icon size="14">mdi-open-in-new</v-icon>
          <span>{{ props.anime.trailer_site === 'youtube' ? 'Watch on YouTube' : 'Open in new tab' }}</span>
        </a>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount, nextTick } from 'vue';
import Plyr from 'plyr';
import 'plyr/dist/plyr.css';
import { formatAnimeFormat, formatSeasonYear } from '~/utils/formatters';
import { prefetchRoute } from '~/router';
import { useSanitizeHtml } from '~/composables/useSanitizeHtml';
import { useSettings } from '~/composables/useSettings';
import { pauseKeyboardShortcuts, resumeKeyboardShortcuts } from '~/composables/useKeyboardShortcuts';
import { filterAdultGenres } from '~/utils/contentFilters';
import CollapsiblePanel from '~/components/CollapsiblePanel.vue';
import ListButton from '~/components/ListButton.vue';
import ProductionNotes from '~/components/ProductionNotes.vue';
import RadarChart from '~/components/RadarChart.vue';
import type { AnimeSummary, NamedItem } from '~/types/entities';

const { sanitizeDescription } = useSanitizeHtml();
const { includeAdult } = useSettings();

const props = defineProps<{
  anime: AnimeSummary;
  isFavorited: boolean;
  filteredGenres: string[];
  similarByOptions: Array<{ id: string; label: string }>;
  hasStudioContext: boolean;
  forceDetailsExpanded?: boolean;
  forceToneGraph?: boolean;
}>();

defineEmits<{
  'toggle-favorite': [];
  'add-to-search': [type: 'studio' | 'genre' | 'tag', value: string];
  'open-similar-view': [section: string];
}>();

const sanitizedDescription = computed(() =>
  props.anime.description ? sanitizeDescription(props.anime.description) : '',
);

const heroCoverRef = ref<HTMLElement | null>(null);
const mobileButtonsVisible = ref(false);
const coverExpanded = ref(false);
const coverOverlayVisible = ref(false);
const coverOverlayOpen = ref(false);
const trailerOpen = ref(false);
const trailerPlayerRef = ref<HTMLDivElement | null>(null);
const trailerCloseBtnRef = ref<{ $el?: HTMLElement } | null>(null);
let plyrInstance: Plyr | null = null;

const trailerEmbedUrl = computed(() => {
  const id = props.anime.trailer_id;
  const site = props.anime.trailer_site;
  if (!id) return null;
  if (site === 'youtube') {
    return `https://www.youtube-nocookie.com/embed/${encodeURIComponent(id)}?autoplay=1&rel=0`;
  }
  if (site === 'dailymotion') {
    return `https://www.dailymotion.com/embed/video/${encodeURIComponent(id)}?autoplay=1`;
  }
  return null;
});

const trailerExternalUrl = computed(() => {
  const id = props.anime.trailer_id;
  const site = props.anime.trailer_site;
  if (!id) return null;
  if (site === 'youtube') return `https://www.youtube.com/watch?v=${encodeURIComponent(id)}`;
  if (site === 'dailymotion') return `https://www.dailymotion.com/video/${encodeURIComponent(id)}`;
  return null;
});

const refocusTrailerCloseBtn = () => {
  const el = trailerCloseBtnRef.value?.$el as HTMLElement | undefined;
  el?.focus?.();
};

const onFullscreenChange = () => {
  if (!trailerOpen.value) return;
  if (!document.fullscreenElement) refocusTrailerCloseBtn();
};

const destroyPlyr = () => {
  if (plyrInstance) {
    try {
      plyrInstance.destroy();
    } catch {
      /* noop */
    }
    plyrInstance = null;
  }
};

// Plyr/YT IFrame API set the iframe's `allow` attribute with `web-share`,
// which Chromium logs an "Unrecognized feature" warning for. Strip it before
// it's set so the browser never parses the unknown token.
const patchIframeAllow = (): (() => void) => {
  const proto = HTMLIFrameElement.prototype as { setAttribute: typeof HTMLElement.prototype.setAttribute };
  const orig = proto.setAttribute;
  proto.setAttribute = function (name: string, value: string) {
    if (name === 'allow' && typeof value === 'string' && value.includes('web-share')) {
      value = value
        .split(/;\s*/)
        .filter(p => p && !/^web-share/i.test(p))
        .join('; ');
    }
    return orig.call(this, name, value);
  };
  return () => {
    proto.setAttribute = orig;
  };
};

watch(trailerOpen, open => {
  if (open) {
    pauseKeyboardShortcuts();
    document.addEventListener('fullscreenchange', onFullscreenChange);
    nextTick(() => {
      if (trailerPlayerRef.value) {
        const restore = patchIframeAllow();
        plyrInstance = new Plyr(trailerPlayerRef.value, {
          autoplay: true,
          youtube: { noCookie: true, rel: 0, modestbranding: 1 },
        });
        // Restore once Plyr is ready (YT iframe has been created by then);
        // fall back to a timeout in case `ready` never fires.
        const restoreOnce = (() => {
          let done = false;
          return () => {
            if (done) return;
            done = true;
            restore();
          };
        })();
        plyrInstance.on('ready', restoreOnce);
        setTimeout(restoreOnce, 5000);
      }
      refocusTrailerCloseBtn();
    });
  } else {
    resumeKeyboardShortcuts();
    destroyPlyr();
    document.removeEventListener('fullscreenchange', onFullscreenChange);
  }
});

onBeforeUnmount(() => {
  if (trailerOpen.value) resumeKeyboardShortcuts();
  destroyPlyr();
  document.removeEventListener('fullscreenchange', onFullscreenChange);
});

const coverSrc = computed(
  () =>
    props.anime.coverImage_extraLarge ||
    props.anime.coverImage_large ||
    props.anime.coverImage ||
    '/placeholder-anime.jpg',
);

const openCover = () => {
  coverExpanded.value = true;
  coverOverlayVisible.value = true;
  requestAnimationFrame(() => {
    coverOverlayOpen.value = true;
  });
};

const closeCover = () => {
  coverExpanded.value = false;
  coverOverlayOpen.value = false;
};

const onCoverTransitionEnd = () => {
  if (!coverOverlayOpen.value) {
    coverOverlayVisible.value = false;
  }
};

const onCoverTap = () => {
  if (window.matchMedia('(hover: none)').matches) {
    if (mobileButtonsVisible.value) {
      mobileButtonsVisible.value = false;
      openCover();
    } else {
      mobileButtonsVisible.value = true;
    }
  } else {
    openCover();
  }
};

const onDocumentClick = (e: Event) => {
  if (mobileButtonsVisible.value && heroCoverRef.value && !heroCoverRef.value.contains(e.target as Node)) {
    mobileButtonsVisible.value = false;
  }
};

const onKeyDown = (e: KeyboardEvent) => {
  if (e.key !== 'Escape') return;
  if (trailerOpen.value) {
    trailerOpen.value = false;
  } else if (coverExpanded.value) {
    closeCover();
  }
};

onMounted(() => {
  document.addEventListener('click', onDocumentClick);
  document.addEventListener('keydown', onKeyDown);
});

onBeforeUnmount(() => {
  document.removeEventListener('click', onDocumentClick);
  document.removeEventListener('keydown', onKeyDown);
});

const descriptionRef = ref<HTMLElement | null>(null);
const descriptionResizeObserver = ref<ResizeObserver | null>(null);
const descriptionExpanded = ref(false);
const descriptionOverflows = ref(false);
const descriptionCollapsedLines = 3;
const detailsExpanded = ref(false);
const notesExpanded = ref(false);
const sourcesExpanded = ref(false);
const toneGraphMode = ref(false);
const toneExpanded = ref(false);
const genresExpanded = ref(false);
const tagsExpanded = ref(false);
const defaultTagCount = 6;
const defaultToneCount = 5;
const toneMaxCount = 10;

const checkDescriptionOverflow = () => {
  const el = descriptionRef.value;
  if (el) {
    const lineHeight = Number.parseFloat(window.getComputedStyle(el).lineHeight || '0');
    const collapsedHeight = lineHeight > 0 ? lineHeight * descriptionCollapsedLines : 0;
    descriptionOverflows.value =
      collapsedHeight > 0 ? el.scrollHeight > collapsedHeight + 1 : el.scrollHeight > el.clientHeight + 1;
  }
};

onMounted(() => {
  nextTick(checkDescriptionOverflow);
  if (typeof ResizeObserver !== 'undefined' && descriptionRef.value) {
    const observer = new ResizeObserver(() => checkDescriptionOverflow());
    observer.observe(descriptionRef.value);
    descriptionResizeObserver.value = observer;
  }
});

onBeforeUnmount(() => {
  descriptionResizeObserver.value?.disconnect();
});

const namedStudios = computed<NamedItem[]>(() =>
  (props.anime.studios || []).filter((studio): studio is NamedItem => typeof studio !== 'string' && !!studio.name),
);

const formatStatus = (status?: string | null) => {
  if (!status) return null;
  return status
    .replace(/_/g, ' ')
    .toLowerCase()
    .replace(/\b\w/g, char => char.toUpperCase());
};

const formatSource = (source?: string | null) => {
  if (!source) return null;
  return source
    .replace(/_/g, ' ')
    .toLowerCase()
    .replace(/\b\w/g, char => char.toUpperCase());
};

const topGenres = computed(() => filterAdultGenres(props.anime.genres, includeAdult.value).filter(Boolean));

const normalizedUrl = (value?: string | null) => {
  if (!value) return null;
  const trimmed = value.trim();
  if (!trimmed) return null;
  if (/^https?:\/\//i.test(trimmed)) return trimmed;
  return `https://${trimmed}`;
};

const anilistMediaPath = computed(() => (props.anime.type === 'MANGA' ? 'manga' : 'anime'));

const sourceLinks = computed(() => {
  const links: Array<{ label: string; url: string }> = [];
  const seen = new Set<string>();
  const pushLink = (label: string, url?: string | null) => {
    const normalized = normalizedUrl(url);
    if (!normalized || seen.has(normalized)) return;
    seen.add(normalized);
    links.push({ label, url: normalized });
  };

  pushLink(
    'AniList',
    props.anime.siteUrl ||
      (props.anime.anilistId ? `https://anilist.co/${anilistMediaPath.value}/${props.anime.anilistId}` : null),
  );
  pushLink('MyAnimeList', props.anime.malId ? `https://myanimelist.net/anime/${props.anime.malId}` : null);
  pushLink('Wikipedia (EN)', props.anime.wikipediaEn);
  pushLink('Wikipedia (JA)', props.anime.wikipediaJa);
  pushLink('LiveChart', props.anime.livechartId ? `https://www.livechart.me/anime/${props.anime.livechartId}` : null);
  pushLink('Notify.moe', props.anime.notifyId ? `https://notify.moe/anime/${props.anime.notifyId}` : null);
  pushLink('TMDb TV', props.anime.tmdbTvId ? `https://www.themoviedb.org/tv/${props.anime.tmdbTvId}` : null);
  pushLink(
    'TMDb Movie',
    props.anime.tmdbMovieId ? `https://www.themoviedb.org/movie/${props.anime.tmdbMovieId}` : null,
  );
  pushLink('TVDB', props.anime.tvdbId ? `https://thetvdb.com/dereferrer/series/${props.anime.tvdbId}` : null);
  pushLink('TVMaze', props.anime.tvmazeId ? `https://www.tvmaze.com/shows/${props.anime.tvmazeId}` : null);
  pushLink('IMDb', props.anime.imdbId ? `https://www.imdb.com/title/${props.anime.imdbId}` : null);
  pushLink('AniDB', props.anime.anidbId ? `https://anidb.net/anime/${props.anime.anidbId}` : null);
  pushLink(
    'Anime News Network',
    props.anime.annId ? `https://www.animenewsnetwork.com/encyclopedia/anime.php?id=${props.anime.annId}` : null,
  );
  pushLink(
    'Anime-Planet',
    props.anime.animeplanetSlug ? `https://www.anime-planet.com/anime/${props.anime.animeplanetSlug}` : null,
  );
  pushLink('AniSearch', props.anime.anisearchId ? `https://www.anisearch.com/anime/${props.anime.anisearchId}` : null);
  pushLink('Annict', props.anime.annictId ? `https://annict.com/works/${props.anime.annictId}` : null);
  pushLink('Kaize', props.anime.kaizeSlug ? `https://kaize.io/anime/${props.anime.kaizeSlug}` : null);
  pushLink('Kitsu', props.anime.kitsuId ? `https://kitsu.io/anime/${props.anime.kitsuId}` : null);
  pushLink('Shikimori', props.anime.shikimoriId ? `https://shikimori.one/animes/${props.anime.shikimoriId}` : null);
  pushLink('Simkl', props.anime.simklId ? `https://simkl.com/anime/${props.anime.simklId}` : null);
  pushLink(
    'Trakt',
    props.anime.traktId
      ? `https://trakt.tv/${props.anime.traktType === 'movie' ? 'movies' : 'shows'}/${props.anime.traktId}`
      : null,
  );
  pushLink(
    'Sakugabooru',
    props.anime.sakugabooruTag
      ? `https://www.sakugabooru.com/post?tags=${encodeURIComponent(props.anime.sakugabooruTag)}`
      : null,
  );

  for (const link of props.anime.externalLinks || []) {
    pushLink(link.site || link.title || 'External link', link.url);
  }

  return links;
});

const visibleGenres = computed(() => topGenres.value.slice(0, defaultTagCount));

const extraGenres = computed(() => topGenres.value.slice(defaultTagCount));

const topTags = computed(() =>
  (props.anime.tags || [])
    .filter(tag => !!tag.name)
    .sort((a, b) => (b.rank ?? 0) - (a.rank ?? 0))
    .map(tag => tag.name),
);

const visibleTags = computed(() => topTags.value.slice(0, defaultTagCount));

const extraTags = computed(() => topTags.value.slice(defaultTagCount));

const radarAxesForChart = computed(() =>
  Object.entries(props.anime.axisVector || {})
    .filter((entry): entry is [string, number] => typeof entry[1] === 'number')
    .map(([name, value]) => ({
      name,
      value,
      absValue: Math.abs(value),
    }))
    .sort((a, b) => b.absValue - a.absValue || a.name.localeCompare(b.name))
    .slice(0, 10)
    .map(({ name, value }) => ({ name, value })),
);

const toneSummary = computed(() =>
  radarAxesForChart.value
    .map(({ name, value }) => {
      const [positive, negative] = name.split(' - ');
      return {
        label: value >= 0 ? positive || name : negative || positive || name,
        strength: Math.abs(value),
      };
    })
    .sort((a, b) => b.strength - a.strength)
    .slice(0, toneMaxCount)
    .map(entry => entry.label),
);

const visibleTone = computed(() => toneSummary.value.slice(0, defaultToneCount));

const extraTone = computed(() => toneSummary.value.slice(defaultToneCount));

const detailFacts = computed(() => {
  const facts = [
    { label: 'Status', value: formatStatus(props.anime.status) },
    { label: 'Episodes', value: props.anime.episodes ? String(props.anime.episodes) : null },
    { label: 'Runtime', value: props.anime.duration ? `${props.anime.duration} min` : null },
    { label: 'Source', value: formatSource(props.anime.source) },
    { label: 'Origin', value: props.anime.countryOfOrigin || null },
  ];

  return facts.filter((fact): fact is { label: string; value: string } => !!fact.value);
});

const hasExpandedDetails = computed(
  () =>
    detailFacts.value.length > 0 ||
    toneSummary.value.length > 0 ||
    topGenres.value.length > 0 ||
    topTags.value.length > 0 ||
    !!props.anime.wikipediaProductionHtml,
);

watch(
  () => props.anime?.anilistId,
  () => {
    descriptionExpanded.value = false;
    detailsExpanded.value = false;
    notesExpanded.value = false;
    sourcesExpanded.value = false;
    toneGraphMode.value = false;
    toneExpanded.value = false;
    genresExpanded.value = false;
    tagsExpanded.value = false;
    nextTick(checkDescriptionOverflow);
  },
);

watch(
  () => props.forceDetailsExpanded,
  forceOpen => {
    if (forceOpen) detailsExpanded.value = true;
  },
  { immediate: true },
);

watch(
  () => props.forceToneGraph,
  forceGraph => {
    if (forceGraph) {
      detailsExpanded.value = true;
      toneGraphMode.value = true;
    }
  },
  { immediate: true },
);
</script>

<style scoped>
.anime-hero {
  margin-bottom: 24px;
  padding-top: 0;
  background: linear-gradient(180deg, rgba(var(--color-bg-rgb), 0.96), rgba(var(--color-bg-rgb), 0.9));
  border: 1px solid rgba(var(--color-text-rgb), 0.12);
  border-radius: var(--radius-xl);
  box-shadow: var(--shadow-xs);
  padding: 18px;
}

.hero-shell {
  display: grid;
  grid-template-columns: 184px minmax(0, 1fr);
  column-gap: 14px;
  row-gap: 10px;
  align-items: start;
}

.hero-aside {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.hero-meta-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.hero-details-shell {
  grid-column: 1 / -1;
  border-top: 1px solid rgba(var(--color-text-rgb), 0.09);
  padding-top: 10px;
}

.hero-cover {
  position: relative;
  border-radius: var(--radius-md);
  overflow: hidden;
  box-shadow: var(--shadow-md);
  border: 1px solid rgba(var(--color-text-rgb), 0.14);
  background: var(--color-surface-alt);
  cursor: zoom-in;
  user-select: none;
  -webkit-user-select: none;
  -webkit-tap-highlight-color: transparent;
}

.hero-cover-img {
  border-radius: var(--radius-md);
}

.hero-card {
  min-width: 0;
  min-height: 0;
  background: transparent;
  border: none;
  border-radius: 0;
  box-shadow: none;
  padding: 4px 10px 6px 0;
}

.hero-info {
  min-width: 0;
}

.hero-info :deep(.v-chip) {
  border-radius: 999px;
  font-weight: 600;
}

.description-text {
  position: relative;
  line-height: 1.6;
  font-size: 0.96rem;
  margin-bottom: 0;
}

.hero-studio-line {
  display: flex;
  align-items: center;
  gap: 8px;
  color: rgba(var(--color-text-rgb), 0.76);
}

.hero-studio-label {
  color: rgba(var(--color-text-rgb), 0.58);
}

.hero-studio-name {
  font-weight: 600;
  color: rgba(var(--color-text-rgb), 0.88);
  text-decoration: none;
}

.hero-studio-name:hover {
  text-decoration: underline;
}

.description-text :deep(p) {
  margin: 0;
}

.description-clamped {
  max-height: calc(3 * 1.6em);
  overflow: hidden;
}

.description-toggle {
  display: inline-block;
  background: none;
  border: none;
  padding: 0;
  cursor: pointer;
  margin-top: 2px;
  line-height: 1.2;
  font-weight: 500;
}

.hero-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.hero-similar-trigger {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-height: 40px;
  padding: 0 14px;
  border: 1px solid rgba(var(--color-primary-rgb), 0.14);
  border-radius: 10px;
  background: rgba(var(--color-primary-rgb), 0.12);
  color: var(--color-accent);
  font-size: 0.9rem;
  font-weight: 700;
  cursor: pointer;
}

.hero-similar-menu {
  min-width: 220px;
  padding: 8px;
  border: 1px solid rgba(var(--color-primary-rgb), 0.14);
  border-radius: 12px;
  background: rgba(var(--color-bg-rgb), 0.98);
  box-shadow: var(--shadow-md);
}

.hero-similar-option {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  min-height: 38px;
  padding: 0 10px;
  border: none;
  border-radius: 8px;
  background: transparent;
  color: rgba(var(--color-text-rgb), 0.84);
  font-size: 0.9rem;
  font-weight: 600;
  text-align: left;
  cursor: pointer;
}

.hero-similar-option:hover {
  background: rgba(var(--color-primary-rgb), 0.08);
}

.hero-details-toggle {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  margin-top: 2px;
  padding: 2px 0;
  border: none;
  background: transparent;
  color: rgba(var(--color-text-rgb), 0.72);
  font-size: 0.83rem;
  font-weight: 700;
  letter-spacing: 0.02em;
  cursor: pointer;
}

.hero-details-toggle__icon--open {
  transform: rotate(180deg);
}

.hero-details-panel {
  margin-top: 10px;
}

.hero-details-facts {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 18px;
}

.hero-detail-fact {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.hero-detail-fact__label {
  color: rgba(var(--color-text-rgb), 0.56);
  font-size: 0.73rem;
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.hero-detail-fact__value {
  color: rgba(var(--color-text-rgb), 0.84);
  font-size: 0.95rem;
  font-weight: 600;
}

.hero-detail-block {
  margin-top: 14px;
}

.hero-detail-block--notes {
  margin-top: 18px;
  padding-top: 14px;
  border-top: 1px solid rgba(var(--color-text-rgb), 0.08);
}

.hero-detail-heading-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 8px;
}

.hero-inline-caret {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  margin-top: 8px;
  margin-left: -2px;
  padding: 0;
  border: none;
  border-radius: 999px;
  background: transparent;
  color: rgba(var(--color-text-rgb), 0.62);
  cursor: pointer;
}

.hero-inline-caret--inline {
  margin-top: 0;
  margin-left: -1px;
  flex: 0 0 auto;
}

.hero-inline-caret:hover {
  background: rgba(var(--color-primary-rgb), 0.08);
}

.hero-inline-caret__icon--open {
  transform: rotate(180deg);
}

.hero-detail-heading {
  margin: 0;
  color: rgba(var(--color-text-rgb), 0.56);
  font-size: 0.73rem;
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.hero-mode-toggle {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 24px;
  padding: 0 8px;
  border: 1px solid rgba(var(--color-primary-rgb), 0.14);
  border-radius: 999px;
  background: rgba(var(--color-primary-rgb), 0.07);
  color: rgba(var(--color-text-rgb), 0.72);
  font-size: 0.73rem;
  font-weight: 700;
  cursor: pointer;
}

.hero-chip-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.hero-chip-row--themes {
  align-items: center;
}

.hero-chip-row--extra {
  margin-top: 8px;
}

.hero-detail-chip {
  display: inline-flex;
  align-items: center;
  min-height: 28px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(var(--color-primary-rgb), 0.12);
  background: rgba(var(--color-primary-rgb), 0.07);
  color: rgba(var(--color-text-rgb), 0.8);
  font-size: 0.82rem;
  font-weight: 600;
  text-decoration: none;
}

.hero-detail-chip--tone {
  background: rgba(var(--color-primary-rgb), 0.12);
  border-color: rgba(var(--color-primary-rgb), 0.16);
}

.hero-radar-shell {
  display: flex;
  justify-content: center;
  width: 100%;
}

.hero-subsection-toggle {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  padding: 0;
  border: none;
  background: transparent;
  color: rgba(var(--color-text-rgb), 0.74);
  font-size: 0.83rem;
  font-weight: 700;
  cursor: pointer;
}

.hero-notes-panel {
  margin-top: 12px;
}

.hero-sources-panel {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 8px;
  margin-top: 12px;
}

.hero-source-link {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  min-height: 38px;
  padding: 0 12px;
  border-radius: 10px;
  border: 1px solid rgba(var(--color-primary-rgb), 0.12);
  background: rgba(var(--color-primary-rgb), 0.06);
  color: rgba(var(--color-text-rgb), 0.82);
  text-decoration: none;
  font-size: 0.86rem;
  font-weight: 600;
}

.hero-source-link:hover {
  background: rgba(var(--color-primary-rgb), 0.1);
  border-color: rgba(var(--color-primary-rgb), 0.18);
}

.hero-btn {
  min-height: 40px;
  padding-inline: 16px;
  border-radius: 10px;
  text-transform: none;
  letter-spacing: 0;
  font-weight: 700;
  box-shadow: none;
}

.hero-btn--secondary {
  background: rgba(var(--color-primary-rgb), 0.12) !important;
  color: var(--color-accent) !important;
  border: 1px solid rgba(var(--color-primary-rgb), 0.14) !important;
}

.action-buttons-bubble {
  position: absolute;
  top: 12px;
  right: 12px;
  display: flex;
  align-items: center;
  background-color: rgba(var(--color-bg-rgb), 0.85) !important;
  backdrop-filter: blur(10px);
  border: 1px solid rgba(var(--color-primary-rgb), 0.2);
  border-radius: var(--radius-pill);
  padding: 4px;
  box-shadow: var(--shadow-md);
  transition: all var(--transition-base);
  opacity: 0;
  pointer-events: none;
  cursor: default;
}

.hero-cover:hover .action-buttons-bubble {
  opacity: 1;
  pointer-events: auto;
}

.button-divider {
  width: 1px;
  height: 32px;
  background: rgba(var(--color-primary-rgb), 0.3);
  margin: 0 4px;
}

.favorite-bubble-btn {
  background-color: transparent !important;
  box-shadow: none !important;
  transition: all 0.2s ease;
}

.favorite-bubble-btn:hover {
  background-color: var(--color-primary-faint) !important;
}

.favorite-bubble-btn :deep(.v-icon) {
  color: var(--color-text) !important;
}

.favorite-bubble-btn.favorited :deep(.v-icon) {
  color: var(--color-error) !important;
}

@media (max-width: 600px) {
  .hero-shell {
    grid-template-columns: 1fr;
    align-items: center;
    gap: 16px;
  }

  .hero-aside {
    width: 156px;
    margin: 0 auto;
  }

  .anime-hero {
    padding: 14px;
  }

  .hero-card {
    min-height: 0;
    padding: 20px;
  }

  .hero-details-facts {
    grid-template-columns: 1fr;
  }

  .hero-standout {
    justify-content: center;
  }

  .hero-info,
  .hero-card {
    text-align: center;
  }

  .hero-info .d-flex {
    justify-content: center;
  }

  .hero-actions {
    justify-content: center;
    gap: 6px;
  }

  .hero-btn--trailer {
    flex-basis: 100%;
  }

  .hero-btn {
    min-height: 36px;
    padding-inline: 12px;
    font-size: 0.82rem;
  }

  .hero-actions > .hero-btn--secondary,
  .hero-actions > .hero-similar-trigger {
    flex: 1 1 0;
    min-width: 0;
    padding-inline: 8px;
  }

  .hero-similar-trigger {
    min-height: 36px;
    padding: 0 12px;
    font-size: 0.82rem;
    gap: 4px;
  }

  .action-buttons-bubble.mobile-visible {
    opacity: 1;
    pointer-events: auto;
  }

  .hero-cover {
    cursor: default;
  }
}

/* Cover lightbox */
.cover-overlay {
  position: fixed;
  inset: 0;
  z-index: 9999;
  display: none;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.85);
  cursor: zoom-out;
  opacity: 0;
  transition: opacity 0.2s ease;
  user-select: none;
  -webkit-user-select: none;
}

.cover-overlay--visible {
  display: flex;
}

.cover-overlay--open {
  opacity: 1;
}

.cover-overlay-close {
  position: absolute;
  top: 16px;
  right: 16px;
  z-index: 1;
  background: rgba(0, 0, 0, 0.5) !important;
  color: white !important;
}

.cover-overlay-img {
  max-height: 90vh;
  max-width: 90vw;
  object-fit: contain;
  border-radius: 8px;
  box-shadow: 0 8px 32px rgba(0, 0, 0, 0.4);
}

.trailer-overlay {
  position: fixed;
  inset: 0;
  z-index: 9999;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.9);
  padding: 24px;
}

.trailer-overlay-close {
  position: absolute;
  top: 16px;
  right: 16px;
  z-index: 1;
  background: rgba(0, 0, 0, 0.5) !important;
  color: white !important;
}

.trailer-modal-content {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  width: min(960px, 100%);
  max-height: 90vh;
}

.trailer-frame-wrap {
  position: relative;
  width: 100%;
  aspect-ratio: 16 / 9;
  border-radius: 8px;
  overflow: hidden;
  box-shadow: 0 8px 32px rgba(0, 0, 0, 0.4);
  background: #000;
}

.trailer-iframe {
  width: 100%;
  height: 100%;
  border: 0;
  display: block;
}

.trailer-external-link {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  font-size: 12px;
  font-weight: 500;
  color: #fff;
  text-decoration: none;
  background: rgba(255, 255, 255, 0.12);
  border-radius: 4px;
  transition: background 0.15s ease;
}

.trailer-external-link:hover {
  background: rgba(255, 255, 255, 0.2);
}
</style>
