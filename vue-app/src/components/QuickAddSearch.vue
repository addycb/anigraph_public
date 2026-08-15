<template>
  <v-autocomplete
    v-model:search="query"
    :items="results"
    :loading="loading"
    item-title="title"
    item-value="id"
    :label="label"
    placeholder="Start typing a title…"
    prepend-inner-icon="mdi-magnify"
    variant="outlined"
    density="comfortable"
    rounded
    hide-details
    :hide-no-data="!query || query.trim().length < 2"
    autocomplete="off"
    clearable
    no-filter
    :menu-props="{ maxHeight: 400 }"
  >
    <!-- Custom item without v-bind="props": clicking toggles the favorite in
         place instead of selecting/closing, so several titles can be added in
         one go. mousedown.prevent keeps the input focused and the menu open. -->
    <template #item="{ item }">
      <v-list-item :title="item.raw.title" :subtitle="item.raw.subtitle" @mousedown.prevent @click="toggle(item.raw)">
        <template #prepend>
          <v-avatar v-if="item.raw.coverImage" :image="item.raw.coverImage" rounded="sm" />
          <v-avatar v-else color="grey">
            <v-icon>mdi-filmstrip</v-icon>
          </v-avatar>
        </template>
        <template #append>
          <v-icon :color="isFavorited(item.raw.id) ? 'error' : undefined">
            {{ isFavorited(item.raw.id) ? 'mdi-heart' : 'mdi-heart-outline' }}
          </v-icon>
        </template>
      </v-list-item>
    </template>

    <template #no-data>
      <v-list-item>
        <v-list-item-title>{{ loading ? 'Searching…' : 'No results found' }}</v-list-item-title>
      </v-list-item>
    </template>
  </v-autocomplete>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue';
import { api, type ApiResultsResponse } from '@/utils/api';
import { useFavorites } from '@/composables/useFavorites';

interface QuickAddItem {
  id: number;
  title: string;
  subtitle: string;
  coverImage?: string;
}

interface UnifiedAnimeResult {
  id: number | string;
  title?: string;
  titleEnglish?: string;
  titleRomaji?: string;
  coverImage?: string;
  seasonYear?: number;
  format?: string;
}

type UnifiedSearchResponse = ApiResultsResponse<{
  anime?: UnifiedAnimeResult[];
}>;

withDefaults(defineProps<{ label?: string }>(), {
  label: 'Search for an anime to heart it',
});

const { isFavorited, toggleFavorite } = useFavorites();

const query = ref('');
const results = ref<QuickAddItem[]>([]);
const loading = ref(false);

let searchTimeout: ReturnType<typeof setTimeout> | null = null;
let requestToken = 0;

watch(query, q => {
  if (searchTimeout) clearTimeout(searchTimeout);
  const token = ++requestToken;
  const trimmed = (q || '').trim();
  if (trimmed.length < 2) {
    results.value = [];
    loading.value = false;
    return;
  }
  loading.value = true;
  searchTimeout = setTimeout(async () => {
    try {
      const res = await api<UnifiedSearchResponse>('/search/unified', {
        params: { q: trimmed, limit: 8, types: 'anime' },
      });
      if (token !== requestToken) return;
      results.value = (res.results?.anime || []).map(a => ({
        id: Number(a.id),
        title: a.titleEnglish || a.titleRomaji || a.title || 'Unknown',
        subtitle: [a.seasonYear, a.format].filter(Boolean).join(' • '),
        coverImage: a.coverImage,
      }));
    } catch (e) {
      if (token !== requestToken) return;
      console.error('quick-add search failed', e);
      results.value = [];
    } finally {
      if (token === requestToken) loading.value = false;
    }
  }, 250);
});

const toggle = async (item: QuickAddItem) => {
  try {
    await toggleFavorite(item.id);
  } catch (e) {
    console.error('quick-add favorite failed', e);
  }
};
</script>
