<template>
  <v-card class="mb-4 external-link-card">
    <v-card-text>
      <div class="d-flex flex-column gap-3">
        <template v-for="(link, index) in links" :key="link.title">
          <v-divider v-if="index > 0" />
          <a
            :href="link.href"
            target="_blank"
            rel="noopener noreferrer"
            class="external-link d-flex align-center text-decoration-none"
          >
            <v-icon class="mr-3" color="primary">{{ link.icon }}</v-icon>
            <div>
              <div class="text-subtitle-1 font-weight-bold">{{ link.title }}</div>
              <div class="text-caption text-medium-emphasis">{{ link.subtitle }}</div>
            </div>
          </a>
        </template>
      </div>
    </v-card-text>
  </v-card>
</template>

<script setup lang="ts">
import { computed } from 'vue';
import type { AnimeSummary } from '~/types/entities';

const props = defineProps<{
  anime: AnimeSummary;
}>();

const links = computed(() => {
  const a = props.anime;
  if (!a) return [];

  const result: Array<{ href: string; icon: string; title: string; subtitle: string }> = [];

  result.push({
    href: `https://anilist.co/anime/${a.anilistId}`,
    icon: 'mdi-open-in-new',
    title: 'AniList',
    subtitle: 'View on AniList',
  });

  if (a.malId) {
    result.push({
      href: `https://myanimelist.net/anime/${a.malId}`,
      icon: 'mdi-open-in-new',
      title: 'MyAnimeList',
      subtitle: 'View on MAL',
    });
  }

  if (a.wikipediaEn) {
    result.push({
      href: a.wikipediaEn,
      icon: 'mdi-wikipedia',
      title: 'Wikipedia (EN)',
      subtitle: 'English Wikipedia article',
    });
  }

  if (a.wikipediaJa) {
    result.push({
      href: a.wikipediaJa,
      icon: 'mdi-wikipedia',
      title: 'Wikipedia (JA)',
      subtitle: 'Japanese Wikipedia article',
    });
  }

  if (a.wikidataQid) {
    result.push({
      href: `https://www.wikidata.org/wiki/${a.wikidataQid}`,
      icon: 'mdi-database-outline',
      title: 'Wikidata',
      subtitle: a.wikidataQid,
    });
  }

  if (a.livechartId) {
    result.push({
      href: `https://www.livechart.me/anime/${a.livechartId}`,
      icon: 'mdi-chart-line',
      title: 'LiveChart',
      subtitle: 'View on LiveChart.me',
    });
  }

  if (a.tmdbTvId || a.tmdbMovieId) {
    result.push({
      href: a.tmdbTvId
        ? `https://www.themoviedb.org/tv/${a.tmdbTvId}`
        : `https://www.themoviedb.org/movie/${a.tmdbMovieId}`,
      icon: 'mdi-movie-open-outline',
      title: 'TMDB',
      subtitle: 'View on The Movie Database',
    });
  }

  if (a.tvdbId) {
    result.push({
      href: `https://thetvdb.com/dereferrer/series/${a.tvdbId}`,
      icon: 'mdi-television',
      title: 'TVDB',
      subtitle: 'View on TheTVDB',
    });
  }

  if (a.sakugabooruTag) {
    result.push({
      href: `https://www.sakugabooru.com/post?tags=${encodeURIComponent(a.sakugabooruTag)}`,
      icon: 'mdi-animation-play-outline',
      title: 'Sakugabooru',
      subtitle: 'Animation clips and key frames',
    });
  }

  if (a.trailer_id && a.trailer_site) {
    result.push({
      href:
        a.trailer_site === 'youtube'
          ? `https://www.youtube.com/watch?v=${a.trailer_id}`
          : `https://www.dailymotion.com/video/${a.trailer_id}`,
      icon: 'mdi-play-circle-outline',
      title: 'Trailer',
      subtitle: `Watch on ${a.trailer_site === 'youtube' ? 'YouTube' : 'Dailymotion'}`,
    });
  }

  return result;
});
</script>

<style scoped>
.external-link-card {
  overflow: hidden;
}

.external-link {
  padding: 12px 8px;
  border-radius: var(--radius-md);
  color: var(--color-text);
  transition: background 0.2s ease;
}

.external-link:hover {
  background: var(--color-primary-faint);
}

.gap-3 {
  gap: 12px;
}
</style>
