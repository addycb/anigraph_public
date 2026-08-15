<template>
  <div class="staff-hero">
    <div class="hero-layout">
      <!-- Staff Image -->
      <div class="hero-cover">
        <v-img
          v-if="staff.image_large || staff.image_medium"
          :src="staff.image_large || staff.image_medium || undefined"
          :alt="staff.name_en || staff.name_ja || undefined"
          cover
          class="hero-cover-img"
        />
        <v-avatar v-else size="180" color="grey" class="hero-avatar">
          <v-icon size="100">mdi-account</v-icon>
        </v-avatar>
      </div>

      <!-- Metadata -->
      <div class="hero-info">
        <!-- Line 1: Name (EN + JA) -->
        <div class="d-flex flex-wrap align-center mb-1" style="gap: 8px">
          <h1 class="text-h4 font-weight-bold">
            {{ staff.name_en || staff.name_ja || 'Unknown Staff' }}
          </h1>
          <span
            v-if="staff.name_en && staff.name_ja && staff.name_en !== staff.name_ja"
            class="text-h6 text-medium-emphasis"
          >
            {{ staff.name_ja }}
          </span>
        </div>
        <!-- Line 2: Occupations -->
        <div v-if="filteredOccupations.length > 0" class="d-flex flex-wrap mb-2" style="gap: 6px">
          <v-chip v-for="occupation in filteredOccupations" :key="occupation" size="small" variant="tonal">
            {{ occupation }}
          </v-chip>
        </div>
        <p v-if="staff.pen_name_en || staff.pen_name_ja" class="text-subtitle-2 text-medium-emphasis mb-2">
          Pen Name: {{ staff.pen_name_en || staff.pen_name_ja }}
        </p>

        <!-- Line 2: Metadata chips -->
        <div v-if="hasMetadata" class="d-flex flex-wrap align-center mb-3" style="gap: 8px">
          <v-chip v-if="staff.gender" size="default" variant="outlined">
            {{ staff.gender }}
          </v-chip>
          <v-chip v-if="staff.dateOfBirth_year" size="default" variant="outlined">
            <v-icon start size="small">mdi-cake-variant</v-icon>
            {{
              formatDate(
                staff.dateOfBirth_year ?? undefined,
                staff.dateOfBirth_month ?? undefined,
                staff.dateOfBirth_day ?? undefined,
              )
            }}
            <span v-if="staff.age" class="ml-1">({{ staff.age }})</span>
          </v-chip>
          <v-chip v-if="staff.dateOfDeath_year" size="default" variant="outlined" color="grey">
            <v-icon start size="small">mdi-cross</v-icon>
            {{
              formatDate(
                staff.dateOfDeath_year ?? undefined,
                staff.dateOfDeath_month ?? undefined,
                staff.dateOfDeath_day ?? undefined,
              )
            }}
          </v-chip>
          <v-chip v-if="staff.homeTown" size="default" variant="outlined">
            <v-icon start size="small">mdi-map-marker</v-icon>
            {{ staff.homeTown }}
          </v-chip>
          <v-chip v-if="staff.bloodType" size="default" variant="outlined">
            {{ staff.bloodType }}
          </v-chip>
        </div>

        <!-- Bio (description) with external links appended inline -->
        <div v-if="staff.description" class="hero-description">
          <div
            ref="descriptionRef"
            class="description-text text-body-2 text-medium-emphasis staff-bio"
            :class="{ 'description-clamped': !descriptionExpanded }"
            v-html="bioWithLinks"
          ></div>
          <button
            v-if="descriptionOverflows"
            class="description-toggle text-caption text-primary"
            @click="descriptionExpanded = !descriptionExpanded"
          >
            {{ descriptionExpanded ? 'Show less' : 'Show more' }}
          </button>
        </div>
        <!-- External links only (when no bio) -->
        <div v-else class="text-body-2 text-medium-emphasis staff-bio" v-html="externalLinksHtml"></div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, nextTick } from 'vue';
import { useSanitizeHtml } from '@/composables/useSanitizeHtml';
import type { StaffSummary } from '@/types/entities';

const { sanitizeBio } = useSanitizeHtml();

const props = defineProps<{
  staff: StaffSummary;
}>();

const hasMetadata = computed(
  () =>
    props.staff.gender ||
    props.staff.dateOfBirth_year ||
    props.staff.dateOfDeath_year ||
    props.staff.homeTown ||
    props.staff.bloodType,
);

const filteredOccupations = computed(() => (props.staff.primaryOccupations || []).filter(Boolean));

// Build external links as markdown fragments
const externalLinksMd = computed(() => {
  const links: string[] = [];
  links.push(`[AniList](https://anilist.co/staff/${props.staff.staff_id})`);
  if (props.staff.sakugabooruTag) {
    links.push(
      `[Sakugabooru](https://www.sakugabooru.com/post?tags=${encodeURIComponent(props.staff.sakugabooruTag)})`,
    );
  }
  return links.join(' | ');
});

const externalLinksHtml = computed(() => {
  return sanitizeBio(externalLinksMd.value);
});

const bioWithLinks = computed(() => {
  let desc = props.staff.description;
  if (!desc) return externalLinksHtml.value;

  // Work at the markdown level before sanitization:
  // 1. Strip __ bold wrapping from lines that are only links/separators
  desc = desc.replace(/^__(\[.+?\]\(.+?\)(\s*\|\s*\[.+?\]\(.+?\))*)__$/m, '$1');

  // 2. Append our links to the first line (which typically has external links)
  const firstNewline = desc.indexOf('\n');
  if (firstNewline > 0) {
    const firstLine = desc.slice(0, firstNewline);
    // If first line contains markdown links, append ours with a separator
    if (/\[.+?\]\(.+?\)/.test(firstLine)) {
      desc = firstLine + ' | ' + externalLinksMd.value + desc.slice(firstNewline);
    } else {
      // First line is text, prepend links as their own line
      desc = externalLinksMd.value + '\n' + desc;
    }
  } else {
    // Single line bio
    if (/\[.+?\]\(.+?\)/.test(desc)) {
      desc = desc + ' | ' + externalLinksMd.value;
    } else {
      desc = externalLinksMd.value + '\n\n' + desc;
    }
  }

  return sanitizeBio(desc);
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
  () => props.staff?.staff_id,
  () => {
    descriptionExpanded.value = false;
    nextTick(checkDescriptionOverflow);
  },
);

const formatDate = (year?: number, month?: number, day?: number) => {
  if (!year) return '';
  const parts: (string | number)[] = [year];
  if (month) {
    const monthNames = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
    parts.unshift(monthNames[month - 1]);
  }
  if (day) {
    parts.unshift(day);
  }
  return parts.join(' ');
};
</script>

<style scoped>
.staff-hero {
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
  margin-top: 4px;
  font-weight: 500;
}

/* Section headings converted from __text__ on its own line */
.staff-bio :deep(h4) {
  margin-top: 1em;
  margin-bottom: 0.25em;
  font-size: 1.1em;
  font-weight: bold;
}

.staff-bio :deep(h4:first-child) {
  margin-top: 0;
}

.staff-bio :deep(a) {
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}

.staff-bio :deep(a:hover) {
  text-decoration: underline;
}

.staff-bio :deep(p) {
  margin-bottom: 0.75em;
}

.staff-bio :deep(ul) {
  padding-left: 1.5em;
  margin-bottom: 0.75em;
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
