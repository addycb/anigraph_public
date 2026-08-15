<template>
  <!-- Inline mode: no card wrapper -->
  <div v-if="html && inline">
    <div
      ref="contentRef"
      class="wikipedia-production-notes text-body-2 text-medium-emphasis"
      :class="{
        'ref-links-only': !showAllWikiLinks,
        'production-notes-collapsed': !disableCollapse && !expanded && overflows,
      }"
      v-html="sanitizedHtml"
    ></div>
    <v-btn
      v-if="!disableCollapse && overflows"
      variant="text"
      size="small"
      color="primary"
      class="mt-2"
      @click="expanded = !expanded"
    >
      {{ expanded ? 'Show less' : 'Read more' }}
      <v-icon end size="small">{{ expanded ? 'mdi-chevron-up' : 'mdi-chevron-down' }}</v-icon>
    </v-btn>
    <p v-if="wikipediaUrl" class="production-notes-source text-caption text-medium-emphasis mt-2">
      Source:
      <a :href="wikipediaUrl" target="_blank" rel="noopener noreferrer">Wikipedia</a>
    </p>
  </div>

  <!-- Standalone card mode (legacy) -->
  <v-card v-else-if="html">
    <v-card-title class="d-flex align-center justify-space-between">
      Production Notes
      <div class="d-flex align-center">
        <v-menu :close-on-content-click="false">
          <template #activator="{ props }">
            <v-btn v-bind="props" icon size="x-small" variant="text" class="ml-2">
              <v-icon size="16">mdi-cog</v-icon>
            </v-btn>
          </template>
          <v-card>
            <v-card-text class="pa-2 px-4 d-flex align-center ga-3">
              <span class="text-body-2">Show all hyperlinks</span>
              <v-switch v-model="showAllWikiLinks" density="compact" hide-details class="flex-grow-0" />
            </v-card-text>
          </v-card>
        </v-menu>
      </div>
    </v-card-title>
    <v-card-text>
      <div
        ref="contentRef"
        class="wikipedia-production-notes"
        :class="{
          'ref-links-only': !showAllWikiLinks,
          'production-notes-collapsed': !disableCollapse && !expanded && overflows,
        }"
        v-html="sanitizedHtml"
      ></div>
      <v-btn
        v-if="!disableCollapse && overflows"
        variant="text"
        size="small"
        color="primary"
        class="mt-2"
        @click="expanded = !expanded"
      >
        {{ expanded ? 'Show less' : 'Read more' }}
        <v-icon end size="small">{{ expanded ? 'mdi-chevron-up' : 'mdi-chevron-down' }}</v-icon>
      </v-btn>
      <p v-if="wikipediaUrl" class="text-caption text-medium-emphasis mt-2">Source: Wikipedia</p>
    </v-card-text>
  </v-card>
</template>

<script setup lang="ts">
import { ref, watch, nextTick, computed } from 'vue';
import { useSanitizeHtml } from '~/composables/useSanitizeHtml';

const props = defineProps<{
  html: string | null | undefined;
  wikipediaUrl?: string | null;
  inline?: boolean;
  disableCollapse?: boolean;
}>();

const { sanitizeWikipediaHtml } = useSanitizeHtml();

const showAllWikiLinks = ref(false);
const expanded = ref(false);
const overflows = ref(false);
const contentRef = ref<HTMLElement | null>(null);

const sanitizedHtml = computed(() => {
  if (!props.html) return '';
  return sanitizeWikipediaHtml(props.html, { wikipediaUrl: props.wikipediaUrl ?? undefined });
});

const checkOverflow = () => {
  if (props.disableCollapse) {
    overflows.value = false;
    return;
  }
  const el = contentRef.value;
  if (el) {
    overflows.value = el.scrollHeight > 300;
  }
};

watch(
  () => props.html,
  html => {
    expanded.value = false;
    overflows.value = false;
    if (!html) return;
    nextTick(() => setTimeout(checkOverflow, 100));
  },
  { immediate: true },
);
</script>

<style scoped>
.wikipedia-production-notes :deep(a) {
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}
.wikipedia-production-notes :deep(a:hover) {
  text-decoration: underline;
}
.wikipedia-production-notes :deep(h2),
.wikipedia-production-notes :deep(h3),
.wikipedia-production-notes :deep(h4) {
  margin-top: 1em;
  margin-bottom: 0.5em;
}
.wikipedia-production-notes :deep(ul),
.wikipedia-production-notes :deep(ol) {
  padding-left: 1.5em;
  margin-bottom: 0.75em;
}
.wikipedia-production-notes :deep(p) {
  margin-bottom: 0.75em;
}

.production-notes-collapsed {
  max-height: 300px;
  overflow: hidden;
  position: relative;
  mask-image: linear-gradient(to bottom, black 60%, transparent 100%);
  -webkit-mask-image: linear-gradient(to bottom, black 60%, transparent 100%);
}
.wikipedia-production-notes :deep(sup) {
  display: none;
}
.wikipedia-production-notes.ref-links-only :deep(a) {
  color: inherit;
  text-decoration: none;
  pointer-events: none;
  cursor: text;
}
.wikipedia-production-notes.ref-links-only :deep(a:hover) {
  text-decoration: none;
}
.wikipedia-production-notes.ref-links-only :deep(.references a),
.wikipedia-production-notes.ref-links-only :deep(.reflist a) {
  color: rgb(var(--v-theme-primary));
  pointer-events: auto;
  cursor: pointer;
}
.wikipedia-production-notes.ref-links-only :deep(.references a:hover),
.wikipedia-production-notes.ref-links-only :deep(.reflist a:hover) {
  text-decoration: underline;
}

.production-notes-source a {
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}

.production-notes-source a:hover {
  text-decoration: underline;
}
</style>
