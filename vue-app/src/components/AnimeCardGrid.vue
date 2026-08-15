<template>
  <DynamicScroller :items="rows" :min-item-size="300" key-field="id" page-mode>
    <template #default="{ item: row, index, active }">
      <DynamicScrollerItem :item="row" :active="active" :data-index="index">
        <v-row>
          <v-col
            v-for="(anime, colIdx) in row.items"
            :key="anime.id || anime.anilistId || `${row.id}-${colIdx}`"
            cols="12"
            sm="6"
            md="4"
            :lg="cardColSize"
          >
            <div class="card-wrap" :class="{ 'card-wrap--selected': isSelected(anime) }">
              <AnimeCard :anime="anime" />
              <!-- In select mode an overlay intercepts clicks (blocking navigation
                   and the card's hover buttons) and toggles selection instead. -->
              <div
                v-if="selectMode"
                class="select-overlay"
                @click.stop.prevent="emit('toggle-select', Number(anime.anilistId))"
              >
                <v-checkbox
                  :model-value="isSelected(anime)"
                  hide-details
                  density="compact"
                  color="primary"
                  class="select-checkbox"
                  @click.stop.prevent="emit('toggle-select', Number(anime.anilistId))"
                />
              </div>
            </div>
          </v-col>
        </v-row>
      </DynamicScrollerItem>
    </template>
  </DynamicScroller>
</template>

<script setup lang="ts">
import { toRef } from 'vue';
import { useVirtualGrid } from '~/composables/useVirtualGrid';
import type { AnimeSummary } from '~/types/entities';

const props = withDefaults(
  defineProps<{
    items: AnimeSummary[];
    cardColSize: string;
    selectMode?: boolean;
    selectedIds?: Set<number>;
  }>(),
  {
    selectMode: false,
    selectedIds: () => new Set<number>(),
  },
);

const emit = defineEmits<{
  'toggle-select': [animeId: number];
}>();

const { rows } = useVirtualGrid(toRef(props, 'items'), toRef(props, 'cardColSize'));

const isSelected = (anime: AnimeSummary) => props.selectedIds.has(Number(anime.anilistId));
</script>

<style scoped>
.card-wrap {
  position: relative;
  height: 100%;
  border-radius: var(--radius-md);
}

.card-wrap--selected {
  outline: 3px solid var(--color-primary);
  outline-offset: 2px;
}

.select-overlay {
  position: absolute;
  inset: 0;
  z-index: 5;
  cursor: pointer;
}

.select-checkbox {
  position: absolute;
  top: 4px;
  left: 4px;
  background-color: rgba(var(--color-overlay-rgb), 0.75);
  backdrop-filter: blur(8px);
  border-radius: var(--radius-pill);
}
</style>
