<template>
  <v-card class="sticky-card">
    <v-card-title class="text-h5 text-wrap">
      {{ anime.title }}
    </v-card-title>
    <div class="cover-image-container">
      <v-img
        :src="anime.coverImage_extraLarge || anime.coverImage_large || anime.coverImage || '/placeholder-anime.jpg'"
        aspect-ratio="0.7"
        contain
      />

      <!-- Action Buttons Overlay -->
      <div class="action-buttons-bubble">
        <v-btn
          icon
          class="favorite-bubble-btn"
          :class="{ favorited: isFavorited }"
          size="large"
          variant="flat"
          @click="$emit('toggle-favorite')"
        >
          <v-icon size="28" color="white">
            {{ isFavorited ? 'mdi-heart' : 'mdi-heart-outline' }}
          </v-icon>
        </v-btn>
        <div class="button-divider"></div>
        <ListButton :anime-id="anime.anilistId" bubble-mode />
      </div>
    </div>
    <v-card-text>
      <div class="mb-3">
        <v-chip v-if="anime.averageScore" color="primary" class="mr-2 mb-1">
          <v-icon start>mdi-star</v-icon>
          {{ anime.averageScore }}
        </v-chip>
        <v-chip v-if="anime.format" class="mr-2 mb-1">
          {{ formatAnimeFormat(anime.format) }}
        </v-chip>
        <v-chip v-if="anime.seasonYear" class="mr-2 mb-1">
          {{ formatSeasonYear(anime.season, anime.seasonYear) }}
        </v-chip>
        <v-chip v-if="anime.status" class="mr-2 mb-1">
          {{ anime.status }}
        </v-chip>
      </div>

      <v-divider v-if="hasInfoSection" class="my-3" />

      <div class="info-section">
        <div
          v-if="hasInfoSection"
          class="d-flex align-center justify-space-between mb-2 cursor-pointer"
          @click="detailsSectionExpanded = !detailsSectionExpanded"
        >
          <h4 class="text-subtitle-2 text-medium-emphasis mb-0">Details</h4>
          <v-icon size="small">{{ detailsSectionExpanded ? 'mdi-chevron-up' : 'mdi-chevron-down' }}</v-icon>
        </div>
        <v-expand-transition>
          <div v-show="detailsSectionExpanded">
            <div v-if="namedStudios.length > 0" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Studios</h4>
              <div v-for="studio in namedStudios" :key="studio.name" class="d-inline-flex align-center mr-1 mb-1 gap-1">
                <v-chip
                  size="small"
                  class="cursor-pointer"
                  @click="$emit('add-to-advanced-search', 'studio', studio.name)"
                >
                  {{ studio.name }}
                  <v-icon end size="large" class="ml-1">mdi-magnify-plus-outline</v-icon>
                </v-chip>
                &nbsp;<RouterLink
                  :to="`/studio/${studio.name}`"
                  class="studio-page-link"
                  @mouseenter.once="prefetchRoute(`/studio/${encodeURIComponent(studio.name)}`)"
                  @focus.once.capture="prefetchRoute(`/studio/${encodeURIComponent(studio.name)}`)"
                >
                  <v-icon size="14">mdi-open-in-new</v-icon>
                </RouterLink>
              </div>
            </div>

            <div v-if="anime.episodes" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Episodes</h4>
              <p>{{ anime.episodes }}</p>
            </div>

            <div v-if="anime.duration" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Duration</h4>
              <p>{{ anime.duration }} min per episode</p>
            </div>

            <div v-if="anime.source" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Source</h4>
              <p>{{ anime.source }}</p>
            </div>

            <div v-if="anime.countryOfOrigin" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Country</h4>
              <p>{{ anime.countryOfOrigin }}</p>
            </div>

            <div v-if="filteredGenres.length > 0" class="mb-3">
              <h4 class="text-subtitle-2 text-medium-emphasis mb-1">Genres</h4>
              <v-chip
                v-for="genre in filteredGenres"
                :key="genre"
                size="small"
                variant="outlined"
                class="mr-1 mb-1 cursor-pointer"
                @click="$emit('add-to-advanced-search', 'genre', genre)"
              >
                {{ genre }}
                <v-icon end size="large" class="ml-1"> mdi-magnify-plus-outline </v-icon>
              </v-chip>
            </div>

            <div v-if="anime.tags && topTags.length > 0" class="mb-3">
              <div class="d-flex align-center justify-space-between mb-1">
                <h4 class="text-subtitle-2 text-medium-emphasis mb-0">Tags</h4>
                <v-btn
                  v-if="topTags.length > 10"
                  variant="text"
                  size="x-small"
                  @click="showAllDetailsTags = !showAllDetailsTags"
                >
                  {{ showAllDetailsTags ? 'Show Less' : 'Show More' }}
                </v-btn>
              </div>
              <v-chip
                v-for="tag in displayedDetailsTags"
                :key="tag.name"
                size="small"
                variant="tonal"
                class="mr-1 mb-1 cursor-pointer"
                @click="$emit('add-to-advanced-search', 'tag', tag.name)"
              >
                {{ tag.name }}
                <v-icon end size="large" class="ml-1"> mdi-magnify-plus-outline </v-icon>
              </v-chip>
            </div>
          </div>
        </v-expand-transition>
      </div>

      <v-divider v-if="hasInfoSection && (relations.length > 0 || loadingRelations)" class="my-3" />

      <!-- Related Works Grid -->
      <div v-if="relations.length > 0 && !loadingRelations" ref="relatedWorksRef" class="related-works-section">
        <div class="d-flex align-center justify-space-between mb-2 cursor-pointer" @click="toggleRelatedWorks">
          <h4 class="text-subtitle-2 text-medium-emphasis mb-0">
            Related
            <span class="text-caption">({{ relations.length }})</span>
          </h4>
          <div class="d-flex align-center">
            <RouterLink
              v-if="anime.franchise"
              :to="`/franchise/${encodeURIComponent(anime.franchise.id)}`"
              class="text-caption text-primary text-decoration-none franchise-link"
              @click.stop
              @mouseenter.once="prefetchRoute(`/franchise/${encodeURIComponent(anime.franchise.id)}`)"
              @focus.once.capture="prefetchRoute(`/franchise/${encodeURIComponent(anime.franchise.id)}`)"
            >
              <v-icon size="small" class="mr-1">mdi-family-tree</v-icon>
              {{ anime.franchise.title }} Franchise
            </RouterLink>
            <v-icon size="small" class="ml-1">{{
              relatedWorksSectionExpanded ? 'mdi-chevron-up' : 'mdi-chevron-down'
            }}</v-icon>
          </div>
        </div>
        <v-expand-transition>
          <div v-show="relatedWorksSectionExpanded">
            <div class="relations-grid">
              <div v-for="rel in relations" :key="`rel-${rel.anilistId}`" class="relation-item">
                <v-tooltip :text="getRelationTitle(rel)" location="top">
                  <template v-slot:activator="{ props }">
                    <v-card
                      v-bind="props"
                      :to="`/anime/${rel.anilistId}`"
                      class="relation-card"
                      :class="{ 'has-long-title': getRelationTitle(rel).length > 23 }"
                      elevation="2"
                      hover
                    >
                      <v-img
                        :src="
                          rel.coverImage_large ||
                          rel.coverImage_extraLarge ||
                          rel.coverImage ||
                          '/placeholder-anime.jpg'
                        "
                        aspect-ratio="0.7"
                        :cover="!landscapeRelations.has(String(rel.anilistId))"
                        height="180"
                        :class="{ 'relation-img--landscape': landscapeRelations.has(String(rel.anilistId)) }"
                      />
                      <v-card-text class="pa-2">
                        <v-chip :color="getRelationColor(rel.relationType || '')" size="x-small" class="mb-1" block>
                          {{ formatRelationType(rel.relationType || '') }}
                        </v-chip>
                        <div class="relation-title-container">
                          <div class="relation-title text-caption">
                            {{ getRelationTitle(rel) }}
                          </div>
                        </div>
                      </v-card-text>
                    </v-card>
                  </template>
                </v-tooltip>
              </div>
            </div>
          </div>
        </v-expand-transition>
      </div>

      <!-- Loading Related Works -->
      <div v-else-if="loadingRelations" class="text-center py-4">
        <v-progress-circular indeterminate color="primary" size="24" />
        <p class="text-caption mt-2">Loading related works...</p>
      </div>
    </v-card-text>
  </v-card>
</template>

<script setup lang="ts">
import { ref, computed, watch, nextTick } from 'vue';
import { RouterLink } from 'vue-router';
import { prefetchRoute } from '~/router';
import { formatAnimeFormat, formatSeasonYear } from '~/utils/formatters';
import ListButton from '~/components/ListButton.vue';
import type { AnimeRelation, AnimeSummary, NamedItem, RankedTag } from '~/types/entities';

const props = defineProps<{
  anime: AnimeSummary;
  isFavorited: boolean;
  relations: AnimeRelation[];
  loadingRelations: boolean;
  filteredGenres: string[];
  topTags: RankedTag[];
}>();

defineEmits<{
  'toggle-favorite': [];
  'add-to-advanced-search': [type: 'studio' | 'genre' | 'tag', value: string];
}>();

const detailsSectionExpanded = ref(false);
const relatedWorksSectionExpanded = ref(false);
const showAllDetailsTags = ref(false);
const relatedWorksRef = ref<HTMLElement | null>(null);
const landscapeRelations = ref<Set<string>>(new Set());
const namedStudios = computed<NamedItem[]>(() =>
  (props.anime.studios || []).filter((studio): studio is NamedItem => typeof studio !== 'string' && !!studio.name),
);

const hasInfoSection = computed(() => {
  const a = props.anime;
  if (!a) return false;
  return !!(
    namedStudios.value.length > 0 ||
    a.episodes ||
    a.duration ||
    a.source ||
    a.countryOfOrigin ||
    props.filteredGenres.length > 0 ||
    (a.tags && props.topTags.length > 0)
  );
});

const displayedDetailsTags = computed(() => {
  if (showAllDetailsTags.value) return props.topTags;
  return props.topTags.slice(0, 10);
});

const toggleRelatedWorks = () => {
  const card = document.querySelector('.sticky-card');
  const scrollBefore = card?.scrollTop || 0;

  relatedWorksSectionExpanded.value = !relatedWorksSectionExpanded.value;

  if (relatedWorksSectionExpanded.value && card) {
    nextTick(() => {
      card.scrollTop = scrollBefore;
      setTimeout(() => {
        if (relatedWorksRef.value) {
          const cardRect = card.getBoundingClientRect();
          const sectionRect = relatedWorksRef.value.getBoundingClientRect();
          const offsetInCard = sectionRect.top - cardRect.top + card.scrollTop;
          card.scrollTo({ top: offsetInCard - 8, behavior: 'smooth' });
        }
      }, 50);
    });
  }
};

const formatRelationType = (type: string) => {
  if (!type) return 'RELATED';
  return type.replace(/_/g, ' ');
};

const getRelationTitle = (relation: AnimeRelation) =>
  relation.title_english || relation.title || relation.title_romaji || 'Unknown';

const getRelationColor = (type: string) => {
  const colors: Record<string, string> = {
    PREQUEL: 'blue',
    SEQUEL: 'green',
    PARENT: 'purple',
    SIDE_STORY: 'orange',
    ALTERNATIVE: 'pink',
    SPIN_OFF: 'cyan',
    SUMMARY: 'amber',
    COMPILATION: 'lime',
    ADAPTATION: 'teal',
    CHARACTER: 'indigo',
    OTHER: 'grey',
  };
  return colors[type] || 'grey';
};

const checkRelationImage = (anilistId: string, src: string) => {
  if (!src || landscapeRelations.value.has(anilistId)) return;
  const img = new Image();
  img.onload = () => {
    if (img.naturalWidth >= img.naturalHeight) {
      landscapeRelations.value = new Set([...landscapeRelations.value, anilistId]);
    }
  };
  img.src = src;
};

watch(
  () => props.anime?.anilistId,
  () => {
    detailsSectionExpanded.value = false;
    relatedWorksSectionExpanded.value = false;
  },
);

watch(
  () => props.relations,
  rels => {
    if (!rels) return;
    for (const rel of rels) {
      const src = rel.coverImage_large || rel.coverImage_extraLarge || rel.coverImage;
      if (src) checkRelationImage(String(rel.anilistId), src);
    }
  },
  { immediate: true },
);
</script>

<style scoped>
.cover-image-container {
  position: relative;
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
}

.cover-image-container:hover .action-buttons-bubble {
  opacity: 1;
  pointer-events: auto;
}

.action-buttons-bubble:hover {
  border-color: rgba(var(--color-primary-rgb), 0.35);
  box-shadow: var(--shadow-lg);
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

.info-section h4 {
  font-weight: 600;
}

.info-section p {
  margin: 0;
}

.sticky-card {
  position: sticky;
  top: 80px;
  max-height: calc(100dvh - 100px);
  overflow-y: auto;
  scrollbar-width: none;
  -ms-overflow-style: none;
}

.sticky-card::-webkit-scrollbar {
  display: none;
}

@media (max-width: 960px) {
  .sticky-card {
    position: static;
    max-height: none;
    overflow-y: visible;
  }
}

.cursor-pointer {
  cursor: pointer;
}

.franchise-link {
  display: flex;
  align-items: center;
  transition: opacity 0.2s ease;
}

.franchise-link:hover {
  opacity: 0.8;
}

.studio-page-link {
  display: inline-flex;
  align-items: center;
  color: var(--color-text-muted);
  opacity: 0.5;
  line-height: 1;
  text-decoration: none;
  transition: opacity 0.2s ease;
}

.studio-page-link:hover {
  opacity: 1;
}

.relations-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.relation-item {
  flex: 0 0 auto;
  width: 130px;
}

.relation-card {
  border-radius: var(--radius-md);
  transition:
    transform var(--transition-fast),
    box-shadow var(--transition-fast);
  overflow: hidden;
}

.relation-card:hover {
  transform: translateY(-4px);
  box-shadow: var(--shadow-md) !important;
}

.relation-img--landscape {
  background: rgba(var(--color-overlay-rgb), 0.8);
}

.relation-img--landscape :deep(img) {
  object-fit: contain !important;
}

.relation-title-container {
  height: 36px;
  overflow: hidden;
  position: relative;
}

.relation-title {
  font-size: 0.75rem;
  line-height: 1.2;
  white-space: normal;
  word-wrap: break-word;
}

@keyframes scroll-title {
  0%,
  10% {
    transform: translateY(0);
  }
  90%,
  100% {
    transform: translateY(calc(-100% + 36px));
  }
}

.relation-card.has-long-title:hover .relation-title {
  animation: scroll-title 3s ease-in-out 0.5s infinite;
}

.gap-1 {
  gap: 4px;
}
</style>
