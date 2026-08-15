<template>
  <div class="studio-hero">
    <div class="hero-layout">
      <!-- Studio Image -->
      <div class="hero-cover">
        <v-img
          v-if="studio.imageUrl"
          :src="studio.imageUrl || undefined"
          :alt="studio.name || undefined"
          aspect-ratio="1"
          contain
          class="hero-cover-img"
        >
          <template #placeholder>
            <div class="d-flex align-center justify-center fill-height">
              <v-progress-circular indeterminate color="primary" size="32" />
            </div>
          </template>
        </v-img>
        <v-avatar v-else size="180" color="primary" class="hero-avatar">
          <v-icon size="100">mdi-domain</v-icon>
        </v-avatar>
      </div>

      <!-- Metadata -->
      <div class="hero-info">
        <!-- Studio Name -->
        <h1 class="text-h4 font-weight-bold mb-2">
          {{ studio.name || 'Unknown Studio' }}
        </h1>

        <!-- Quick Stats -->
        <div class="d-flex flex-wrap align-center mb-3" style="gap: 8px">
          <v-chip size="default" variant="outlined">
            {{ totalProductionsCount }} {{ totalProductionsCount === 1 ? 'Production' : 'Productions' }}
          </v-chip>
          <v-chip size="default" variant="outlined"> {{ totalMainCount }} Main </v-chip>
          <v-chip size="default" variant="outlined"> {{ totalSupportingCount }} Supporting </v-chip>
          <v-chip v-if="overallAverageScore > 0" size="default" variant="outlined" color="warning">
            <v-icon size="small">mdi-star</v-icon>{{ parseFloat(overallAverageScore.toFixed(1)) }} avg
          </v-chip>
        </div>

        <!-- About / Wikipedia content -->
        <div v-if="studio.wikipediaContentHtml || studio.description" class="hero-description">
          <div
            ref="descriptionRef"
            class="description-text text-body-2 text-medium-emphasis studio-about"
            :class="{ 'description-clamped': !descriptionExpanded, 'ref-links-only': !showAllWikiLinks }"
            v-html="aboutHtml"
          ></div>
          <div class="d-flex align-center mt-1" style="gap: 8px">
            <button
              v-if="descriptionOverflows"
              class="description-toggle text-caption text-primary"
              @click="descriptionExpanded = !descriptionExpanded"
            >
              {{ descriptionExpanded ? 'Show less' : 'Show more' }}
            </button>
            <a
              v-if="studio.wikipediaEn"
              :href="studio.wikipediaEn"
              target="_blank"
              rel="noopener noreferrer"
              class="text-caption text-medium-emphasis text-decoration-none d-flex align-center"
            >
              <v-icon size="14" class="mr-1">mdi-wikipedia</v-icon>
              Wikipedia
              <v-icon size="12" class="ml-1">mdi-open-in-new</v-icon>
            </a>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, nextTick } from 'vue';
import { useSanitizeHtml } from '@/composables/useSanitizeHtml';
import type { NamedItem } from '@/types/entities';

const { sanitizeWikipediaHtml } = useSanitizeHtml();

interface StudioSummary {
  studio_id?: string | number | null;
  name?: string | null;
  imageUrl?: string | null;
  wikipediaEn?: string | null;
  wikipediaContentHtml?: string | null;
  wikipediaUrl?: string | null;
  founded?: string | null;
  headquarters?: string | null;
  notableWorks?: Array<string | NamedItem>;
  description?: string | null;
}

const props = defineProps<{
  studio: StudioSummary;
  totalProductionsCount: number;
  totalMainCount: number;
  totalSupportingCount: number;
  overallAverageScore: number;
  showAllWikiLinks: boolean;
}>();

const aboutHtml = computed(() => {
  if (props.studio.wikipediaContentHtml) {
    return sanitizeWikipediaHtml(props.studio.wikipediaContentHtml, {
      wikipediaUrl: props.studio.wikipediaEn || undefined,
      stripTopHeading: false,
    });
  }
  if (props.studio.description) {
    return `<p>${props.studio.description}</p>`;
  }
  return '';
});

const descriptionRef = ref<HTMLElement | null>(null);
const descriptionExpanded = ref(false);
const descriptionOverflows = ref(false);

const checkDescriptionOverflow = () => {
  const el = descriptionRef.value;
  if (el) {
    descriptionOverflows.value = el.scrollHeight > el.clientHeight + 1;
  }
};

onMounted(() => {
  nextTick(checkDescriptionOverflow);
});

watch(
  () => props.studio?.studio_id,
  () => {
    descriptionExpanded.value = false;
    nextTick(checkDescriptionOverflow);
  },
);

watch(aboutHtml, () => {
  nextTick(checkDescriptionOverflow);
});
</script>

<style scoped>
.studio-hero {
  margin-bottom: 16px;
  background: var(--gradient-surface-card);
  border: 1px solid var(--color-primary-border);
  border-radius: var(--radius-lg);
  padding: 24px;
  box-shadow: var(--shadow-xs);
}

.hero-layout {
  display: flex;
  gap: 24px;
  align-items: flex-start;
}

.hero-cover {
  flex: 0 0 200px;
  width: 200px;
  max-width: 200px;
  border-radius: var(--radius-md);
  overflow: hidden;
}

.hero-cover-img {
  border-radius: var(--radius-md);
  aspect-ratio: 2 / 3;
}

.hero-avatar {
  border-radius: var(--radius-md) !important;
}

.hero-info {
  flex: 1;
  min-width: 0;
  padding-top: 4px;
}

.description-text {
  line-height: 1.5;
}

.description-clamped {
  display: -webkit-box;
  -webkit-line-clamp: 5;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.description-toggle {
  background: none;
  border: none;
  padding: 0;
  cursor: pointer;
  font-weight: 500;
}

.studio-about :deep(a) {
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}
.studio-about :deep(a:hover) {
  text-decoration: underline;
}
.studio-about :deep(h2),
.studio-about :deep(h3),
.studio-about :deep(h4) {
  margin-top: 1em;
  margin-bottom: 0.5em;
}
.studio-about :deep(ul),
.studio-about :deep(ol) {
  padding-left: 1.5em;
  margin-bottom: 0.75em;
}
.studio-about :deep(p) {
  margin-bottom: 0.75em;
}
.studio-about :deep(sup) {
  display: none;
}
.studio-about.ref-links-only :deep(a) {
  color: inherit;
  text-decoration: none;
  pointer-events: none;
  cursor: text;
}
.studio-about.ref-links-only :deep(a:hover) {
  text-decoration: none;
}
.studio-about.ref-links-only :deep(.references a),
.studio-about.ref-links-only :deep(.reflist a) {
  color: rgb(var(--v-theme-primary));
  pointer-events: auto;
  cursor: pointer;
}
.studio-about.ref-links-only :deep(.references a:hover),
.studio-about.ref-links-only :deep(.reflist a:hover) {
  text-decoration: underline;
}

/* Mobile: stack vertically */
@media (max-width: 600px) {
  .hero-layout {
    flex-direction: column;
    align-items: center;
    text-align: center;
  }

  .hero-cover {
    flex: 0 0 auto;
    width: 160px;
  }

  .hero-info {
    width: 100%;
  }

  .hero-info .d-flex {
    justify-content: center;
  }
}
</style>
