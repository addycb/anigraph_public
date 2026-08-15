<template>
  <div class="d-flex align-center" style="gap: 8px">
    <v-select
      :model-value="sortBy"
      :items="sortOptions"
      label="Sort by"
      variant="outlined"
      density="compact"
      hide-details
      style="max-width: 150px"
      @update:model-value="$emit('update:sortBy', $event)"
    />
    <v-btn
      icon
      color="primary"
      variant="tonal"
      density="compact"
      :title="sortOrder === 'desc' ? 'Descending' : 'Ascending'"
      @click="$emit('toggle-order')"
    >
      <v-icon>{{ sortOrder === 'desc' ? 'mdi-arrow-down' : 'mdi-arrow-up' }}</v-icon>
    </v-btn>
  </div>
</template>

<script setup lang="ts">
defineProps<{
  sortBy: string;
  sortOrder: 'asc' | 'desc';
  sortOptions: Array<{ value: string; title: string }>;
}>();

defineEmits<{
  'update:sortBy': [value: string];
  'toggle-order': [];
}>();
</script>
