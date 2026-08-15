<template>
  <div>
    <!-- No shared staff -->
    <div v-if="sharedStaff.length === 0" class="text-center py-8 text-medium-emphasis">
      <v-icon size="48" color="grey">mdi-account-group</v-icon>
      <p class="mt-2">No shared staff found between the selected anime.</p>
    </div>

    <template v-else>
      <!-- View Mode Toggle -->
      <div class="d-flex align-center flex-wrap mb-3" style="gap: 12px">
        <v-btn-toggle v-model="viewMode" mandatory dense>
          <v-btn value="graph" size="small">
            <v-icon start>mdi-graph</v-icon>
            Graph
          </v-btn>
          <v-btn value="staff" size="small">
            <v-icon start>mdi-account-group</v-icon>
            Shared Staff
            <v-chip v-if="sharedStaff.length > 0" size="x-small" class="ml-1" color="primary">
              {{ sharedStaff.length }}
            </v-chip>
          </v-btn>
        </v-btn-toggle>
      </div>

      <!-- Graph View -->
      <div v-show="viewMode === 'graph'" ref="graphContainer" class="compare-graph-wrapper">
        <div ref="graphRef" class="compare-graph-container"></div>

        <!-- Top-right controls: settings + fullscreen -->
        <div class="compare-graph-controls">
          <v-menu location="bottom end" :attach="graphContainer || undefined" :scroll-strategy="'close'">
            <template #activator="{ props: aProps }">
              <v-btn icon size="small" v-bind="aProps" variant="elevated" color="white" title="Graph settings">
                <v-icon>mdi-cog</v-icon>
              </v-btn>
            </template>
            <v-list density="compact" width="260" class="graph-menu-list" @click.stop>
              <v-list-subheader>Graph Settings</v-list-subheader>
              <div class="graph-menu-list__switch-row">
                <v-switch
                  v-model="useCategoryNodes"
                  density="compact"
                  hide-details
                  inset
                  color="primary"
                  label="Group by category"
                />
              </div>
            </v-list>
          </v-menu>
          <v-btn
            icon
            size="small"
            variant="elevated"
            color="white"
            :title="isFullscreen ? 'Exit fullscreen' : 'Fullscreen'"
            @click="toggleFullscreen"
          >
            <v-icon>{{ isFullscreen ? 'mdi-fullscreen-exit' : 'mdi-fullscreen' }}</v-icon>
          </v-btn>
        </div>

        <transition name="fade">
          <div
            v-if="hoveredEdgeLabel"
            class="graph-edge-label"
            :style="{
              borderColor: hoveredEdgeCategory ? categoryColors[hoveredEdgeCategory] : 'var(--color-primary)',
            }"
          >
            {{ hoveredEdgeLabel }}
          </div>
        </transition>

        <!-- Hover Preview: Anime -->
        <transition name="fade-hover">
          <div
            v-if="hoveredAnimeNode"
            class="compare-hover-preview"
            :style="{ left: hoveredAnimeNode.x + 'px', top: hoveredAnimeNode.y + 'px' }"
          >
            <AnimePreviewCard :anime="hoveredAnimeNode.node" />
          </div>
        </transition>

        <!-- Hover Preview: Staff -->
        <transition name="fade-hover">
          <div
            v-if="hoveredStaffNode && !clickedStaff"
            class="compare-hover-preview"
            :style="{ left: hoveredStaffNode.x + 'px', top: hoveredStaffNode.y + 'px' }"
          >
            <StaffPreviewCard
              :staff="hoveredStaffNode.node"
              :roles="hoveredStaffNode.roles"
              :category-color="groupColors[hoveredStaffNode.node.category || 'other']"
            />
          </div>
        </transition>

        <!-- Click Overlay: Category staff list -->
        <transition name="fade-hover">
          <div
            v-if="clickedCategory"
            class="staff-overlay"
            :style="{ left: clickedCategory.x + 'px', top: clickedCategory.y + 'px' }"
            @click.stop
          >
            <v-card elevation="8" rounded="lg" class="staff-click-card">
              <v-btn icon size="x-small" variant="text" class="staff-click-card__close" @click="clickedCategory = null">
                <v-icon size="16">mdi-close</v-icon>
              </v-btn>

              <!-- Header: category color dot + title + count -->
              <div class="staff-click-card__header">
                <div class="category-color-swatch" :style="{ backgroundColor: clickedCategory.group.color }"></div>
                <div class="staff-click-card__info">
                  <div class="staff-click-card__name">{{ clickedCategory.group.title }}</div>
                  <div class="staff-click-card__subtext">{{ clickedCategory.group.staff.length }} shared staff</div>
                </div>
              </div>

              <v-divider />

              <!-- Staff list with per-anime connection dots -->
              <div class="staff-click-card__anime-list">
                <div v-for="member in clickedCategoryMembers" :key="String(member.id)" class="category-staff-row">
                  <RouterLink
                    :to="`/staff/${String(member.id).replace('staff-', '')}`"
                    class="category-staff-row__main"
                    @click="clickedCategory = null"
                    @mouseenter.once="
                      prefetchRoute(`/staff/${encodeURIComponent(String(member.id).replace('staff-', ''))}`)
                    "
                    @focus.once.capture="
                      prefetchRoute(`/staff/${encodeURIComponent(String(member.id).replace('staff-', ''))}`)
                    "
                  >
                    <v-avatar v-if="member.image" size="32" class="flex-shrink-0">
                      <v-img :src="member.image" />
                    </v-avatar>
                    <v-avatar v-else color="grey" size="32" class="flex-shrink-0">
                      <v-icon size="small">mdi-account</v-icon>
                    </v-avatar>
                    <div class="category-staff-row__body">
                      <div class="category-staff-row__name">{{ member.label }}</div>
                      <div class="category-staff-row__count">
                        {{ member.animeEntries.length }} of {{ animeList.length }} anime
                      </div>
                    </div>
                  </RouterLink>
                  <!-- Compared-anime thumbnails they connect to -->
                  <div class="category-staff-row__anime-thumbs">
                    <RouterLink
                      v-for="entry in member.animeEntries"
                      :key="String(entry.anime.anilistId)"
                      :to="`/anime/${entry.anime.anilistId}`"
                      :title="`${entry.title} — ${entry.roles.join(', ') || 'Unknown role'}`"
                      class="category-staff-row__thumb"
                      :style="{ borderColor: COMPARE_ANIME_COLORS[entry.compareIndex % COMPARE_ANIME_COLORS.length] }"
                      @click="clickedCategory = null"
                      @mouseenter.once="prefetchRoute(`/anime/${encodeURIComponent(String(entry.anime.anilistId))}`)"
                      @focus.once.capture="prefetchRoute(`/anime/${encodeURIComponent(String(entry.anime.anilistId))}`)"
                    >
                      <v-avatar
                        :image="
                          entry.anime.coverImage_extraLarge ||
                          entry.anime.coverImage_large ||
                          entry.anime.coverImage ||
                          undefined
                        "
                        size="26"
                        rounded="sm"
                      />
                    </RouterLink>
                  </div>
                </div>
              </div>
            </v-card>
          </div>
        </transition>

        <!-- Click Overlay: Shared Staff roles per anime -->
        <transition name="fade-hover">
          <div
            v-if="clickedStaff"
            class="staff-overlay"
            :style="{ left: clickedStaff.x + 'px', top: clickedStaff.y + 'px' }"
            @click.stop
          >
            <v-card elevation="8" rounded="lg" class="staff-click-card">
              <v-btn icon size="x-small" variant="text" class="staff-click-card__close" @click="clickedStaff = null">
                <v-icon size="16">mdi-close</v-icon>
              </v-btn>

              <!-- Header: avatar + name + category band (matches StaffPreviewCard style) -->
              <div class="staff-click-card__header">
                <v-avatar size="56" class="staff-click-card__avatar">
                  <v-img v-if="clickedStaff.node.image" :src="clickedStaff.node.image" />
                  <v-icon v-else size="28">mdi-account</v-icon>
                </v-avatar>
                <div class="staff-click-card__info">
                  <div class="staff-click-card__name">{{ clickedStaff.node.label }}</div>
                  <div
                    v-if="clickedStaffCategoryLabel"
                    class="staff-click-card__category"
                    :style="{ borderLeftColor: categoryColors[clickedStaff.node.category || 'other'] }"
                  >
                    {{ clickedStaffCategoryLabel }}
                  </div>
                </div>
              </div>

              <v-divider />

              <!-- Shared-across summary -->
              <div class="staff-click-card__shared-header">
                In
                <span class="staff-click-card__shared-count">
                  {{ clickedStaffRoles.length }} of {{ animeList.length }}
                </span>
                compared anime
              </div>

              <!-- Per-anime breakdown with cover thumbs -->
              <div class="staff-click-card__anime-list">
                <RouterLink
                  v-for="entry in clickedStaffRoles"
                  :key="String(entry.anime.anilistId)"
                  :to="`/anime/${entry.anime.anilistId}`"
                  class="staff-click-card__anime-row"
                  @click="clickedStaff = null"
                  @mouseenter.once="prefetchRoute(`/anime/${encodeURIComponent(String(entry.anime.anilistId))}`)"
                  @focus.once.capture="prefetchRoute(`/anime/${encodeURIComponent(String(entry.anime.anilistId))}`)"
                >
                  <v-avatar
                    :image="
                      entry.anime.coverImage_extraLarge ||
                      entry.anime.coverImage_large ||
                      entry.anime.coverImage ||
                      undefined
                    "
                    size="36"
                    rounded="sm"
                  />
                  <div class="staff-click-card__anime-body">
                    <div class="staff-click-card__anime-title">{{ entry.title }}</div>
                    <div class="staff-click-card__role-chips">
                      <v-chip
                        v-for="role in entry.roles"
                        :key="role"
                        size="x-small"
                        variant="tonal"
                        color="primary"
                        class="staff-click-card__role-chip"
                      >
                        {{ role }}
                      </v-chip>
                    </div>
                  </div>
                </RouterLink>
              </div>

              <v-divider />

              <v-card-actions class="px-3 py-2">
                <v-btn
                  size="small"
                  variant="tonal"
                  color="primary"
                  :to="`/staff/${String(clickedStaff.node.id).replace('staff-', '')}`"
                  block
                  @click="clickedStaff = null"
                >
                  View Profile
                </v-btn>
              </v-card-actions>
            </v-card>
          </div>
        </transition>
      </div>

      <!-- Staff List View -->
      <div v-show="viewMode === 'staff'">
        <div class="shared-staff-list">
          <v-expansion-panels multiple>
            <template v-for="group in staffByGroup" :key="group.key">
              <v-expansion-panel v-if="group.staff.length > 0" :value="group.key">
                <v-expansion-panel-title>
                  <div class="d-flex align-center w-100">
                    <div
                      class="group-color-dot mr-2"
                      :style="{ backgroundColor: groupColors[group.key] || '#9e9e9e' }"
                    ></div>
                    <span class="text-subtitle-1 font-weight-medium">{{ group.title }}</span>
                    <span class="text-caption text-medium-emphasis ml-2">({{ group.staff.length }})</span>
                  </div>
                </v-expansion-panel-title>
                <v-expansion-panel-text>
                  <v-list density="compact">
                    <v-list-item v-for="member in group.staff" :key="member.id" :to="`/staff/${member.id}`">
                      <template #prepend>
                        <v-avatar v-if="member.image" size="32" class="mr-2">
                          <v-img :src="member.image" />
                        </v-avatar>
                        <v-avatar v-else color="grey" size="32" class="mr-2">
                          <v-icon size="small">mdi-account</v-icon>
                        </v-avatar>
                      </template>
                      <v-list-item-title>{{ member.name }}</v-list-item-title>
                      <v-list-item-subtitle class="staff-roles-scroll">
                        {{ member.roles.join(', ') }}
                      </v-list-item-subtitle>
                      <template #append>
                        <v-chip size="x-small" color="primary" variant="tonal">
                          {{ member.count }}/{{ animeList.length }} anime
                        </v-chip>
                      </template>
                    </v-list-item>
                  </v-list>
                </v-expansion-panel-text>
              </v-expansion-panel>
            </template>
          </v-expansion-panels>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount, watch, nextTick } from 'vue';
import { useRouter, RouterLink } from 'vue-router';
import { prefetchRoute } from '~/router';
import { select, zoom as d3Zoom, zoomIdentity, zoomTransform, drag } from 'd3';
import type { GraphData, GraphNode, GraphLink } from '~/types/graph';
import type { AnimeSummary } from '~/types/entities';
import {
  CATEGORY_GROUPS,
  CATEGORY_TO_GROUP,
  STAFF_CATEGORIES,
  GROUP_COLORS as groupColors,
  CATEGORY_COLORS as categoryColors,
  categorizeRole,
  getGroupByKey,
} from '~/utils/staffCategories';
import { toMediumImageVariant } from '~/utils/graphHelpers';
import AnimePreviewCard from '~/components/AnimePreviewCard.vue';
import StaffPreviewCard from '~/components/StaffPreviewCard.vue';

interface SharedStaffMember {
  id: string | number;
  name: string;
  image?: string;
  count: number;
  roles: string[];
}

const props = defineProps<{
  animeList: Array<
    AnimeSummary & {
      staff?: unknown[];
      coverImage?: string | null;
      coverImage_large?: string | null;
      coverImage_extraLarge?: string | null;
    }
  >;
  graphDataMap: Record<string, GraphData | null>;
  sharedStaff: SharedStaffMember[];
}>();

const router = useRouter();
const graphRef = ref<HTMLElement | null>(null);
const graphContainer = ref<HTMLElement | null>(null);
const viewMode = ref<'graph' | 'staff'>('graph');
const useCategoryNodes = ref(true);
const isFullscreen = ref(false);

const isMobileTouch =
  typeof window !== 'undefined' && (window.matchMedia?.('(pointer: coarse)').matches || window.innerWidth < 768);

const toggleFullscreen = async () => {
  const el = graphContainer.value;
  if (!el) return;

  if (isMobileTouch) {
    isFullscreen.value = !isFullscreen.value;
    if (isFullscreen.value) {
      el.classList.add('mobile-fullscreen');
      document.body.style.overflow = 'hidden';
    } else {
      el.classList.remove('mobile-fullscreen');
      document.body.style.overflow = '';
    }
    setTimeout(() => renderGraph(), 100);
    return;
  }

  if (!isFullscreen.value) {
    try {
      await el.requestFullscreen();
    } catch (e) {
      console.error(e);
    }
  } else {
    try {
      await document.exitFullscreen();
    } catch (e) {
      console.error(e);
    }
  }
};

const handleFullscreenChange = () => {
  isFullscreen.value = !!document.fullscreenElement;
  nextTick(() => renderGraph());
};

interface CategoryGroupNodeData {
  key: string;
  title: string;
  color: string;
  staff: GraphNode[];
  connectedComparedAnime: Set<string>;
  connectedOtherAnime: Set<string>;
}
const clickedCategory = ref<{ node: GraphNode; x: number; y: number; group: CategoryGroupNodeData } | null>(null);

// Hover state (matching GraphVisualization)
const hoveredAnimeNode = ref<{ node: MergedNode; x: number; y: number } | null>(null);
const hoveredStaffNode = ref<{ node: MergedNode; x: number; y: number; roles: string[] } | null>(null);
const hoveredEdgeLabel = ref<string | null>(null);
const hoveredEdgeCategory = ref<string | null>(null);

// Click overlay for shared staff
const clickedStaff = ref<{ node: MergedNode; x: number; y: number } | null>(null);

const clickedCategoryMembers = computed(() => {
  const group = clickedCategory.value?.group;
  if (!group) return [];
  return group.staff.map(member => {
    const rolesByAnime = (member as MergedNode)._rolesByAnime || {};
    const animeEntries = props.animeList
      .map((a, idx) => {
        const key = `anime-${a.anilistId}`;
        const roles = rolesByAnime[key];
        if (!roles || roles.length === 0) return null;
        return {
          anime: a,
          compareIndex: idx,
          title: a.titleEnglish || a.title || a.titleRomaji || 'Unknown',
          roles,
        };
      })
      .filter((e): e is NonNullable<typeof e> => e !== null);
    return {
      id: member.id,
      label: member.label,
      image: member.image,
      animeEntries,
    };
  });
});

const clickedStaffCategoryLabel = computed(() => {
  const cat = clickedStaff.value?.node.category;
  if (!cat || cat === 'other') return null;
  const def = STAFF_CATEGORIES.find(c => c.key === cat);
  return def ? def.title_en : null;
});

const clickedStaffRoles = computed(() => {
  const staff = clickedStaff.value?.node;
  if (!staff?._rolesByAnime) return [];
  return props.animeList
    .filter(a => staff._rolesByAnime![`anime-${a.anilistId}`])
    .map(a => ({
      anime: a,
      title: a.titleEnglish || a.title || a.titleRomaji || 'Unknown',
      roles: staff._rolesByAnime![`anime-${a.anilistId}`] || [],
    }));
});

const COMPARE_ANIME_COLORS = ['#2196F3', '#FF5722', '#4CAF50', '#9C27B0'];

// iOS WebKit detection (CSS text-shadow causes ghost labels)
const isIOSWebKit =
  typeof navigator !== 'undefined' &&
  (/iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1));

// Categorize shared staff into groups (for staff list tab)
const staffByGroup = computed(() => {
  const groups: { key: string; title: string; staff: SharedStaffMember[] }[] = [];

  for (const group of CATEGORY_GROUPS) {
    const childKeys = new Set(group.children);
    const groupStaff = props.sharedStaff.filter(member => {
      return member.roles.some(role => {
        const catKey = categorizeRole(role);
        return childKeys.has(catKey);
      });
    });
    if (groupStaff.length > 0) {
      groups.push({ key: group.key, title: group.title_en, staff: groupStaff });
    }
  }

  const categorizedIds = new Set(groups.flatMap(g => g.staff.map(s => s.id)));
  const otherStaff = props.sharedStaff.filter(m => !categorizedIds.has(m.id));
  if (otherStaff.length > 0) {
    groups.push({ key: 'other', title: 'Other', staff: otherStaff });
  }

  return groups;
});

// ── Graph data merging ──

interface MergedNode extends GraphNode {
  _compared?: boolean;
  _compareIndex?: number;
  _shared?: boolean;
  _sharedCount?: number;
  _roles?: string[];
  _rolesByAnime?: Record<string, string[]>;
  _connectedTo?: Set<string>;
}

function stripEpisodes(role: string) {
  return role.replace(/\s*\(.*?\)\s*/g, '').trim();
}

function mergeGraphs() {
  const compareIds = new Set(props.animeList.map(a => `anime-${a.anilistId}`));
  const nodeMap = new Map<string, MergedNode>();
  const linkSet = new Set<string>();
  const links: GraphLink[] = [];
  const staffToComparedAnime = new Map<string, Set<string>>();
  const staffRoles = new Map<string, Set<string>>();
  const staffRolesByAnime = new Map<string, Map<string, Set<string>>>();

  for (const anime of props.animeList) {
    const gd = props.graphDataMap[String(anime.anilistId)];
    if (!gd) continue;

    for (const node of gd.nodes) {
      const id = String(node.id);
      if (!nodeMap.has(id)) {
        nodeMap.set(id, { ...node, _connectedTo: new Set() });
      }
    }

    for (const link of gd.links) {
      const sid = String(typeof link.source === 'object' ? link.source.id : link.source);
      const tid = String(typeof link.target === 'object' ? link.target.id : link.target);
      const key = `${sid}|${tid}`;
      if (!linkSet.has(key)) {
        linkSet.add(key);
        links.push({ ...link, source: sid, target: tid });
      }

      if (sid.startsWith('staff-') && compareIds.has(tid)) {
        if (!staffToComparedAnime.has(sid)) staffToComparedAnime.set(sid, new Set());
        staffToComparedAnime.get(sid)!.add(tid);
      }
      if (tid.startsWith('staff-') && compareIds.has(sid)) {
        if (!staffToComparedAnime.has(tid)) staffToComparedAnime.set(tid, new Set());
        staffToComparedAnime.get(tid)!.add(sid);
      }

      const staffId = sid.startsWith('staff-') ? sid : tid.startsWith('staff-') ? tid : null;
      const animeIdForLink = sid.startsWith('anime-') ? sid : tid.startsWith('anime-') ? tid : null;
      if (staffId && link.role) {
        if (!staffRoles.has(staffId)) staffRoles.set(staffId, new Set());
        const roles = Array.isArray(link.role) ? link.role : [link.role];
        roles.forEach(r => staffRoles.get(staffId)!.add(stripEpisodes(r)));

        if (animeIdForLink && compareIds.has(animeIdForLink)) {
          if (!staffRolesByAnime.has(staffId)) staffRolesByAnime.set(staffId, new Map());
          const animeMap = staffRolesByAnime.get(staffId)!;
          if (!animeMap.has(animeIdForLink)) animeMap.set(animeIdForLink, new Set());
          roles.forEach(r => animeMap.get(animeIdForLink)!.add(stripEpisodes(r)));
        }
      }
    }
  }

  // Mark compared anime nodes
  props.animeList.forEach((anime, idx) => {
    const id = `anime-${anime.anilistId}`;
    const node = nodeMap.get(id);
    if (node) {
      node._compared = true;
      node._compareIndex = idx;
      node.image = anime.coverImage_extraLarge || anime.coverImage_large || anime.coverImage || node.image;
    }
  });

  // Mark shared staff
  for (const [staffId, connectedAnime] of staffToComparedAnime) {
    const node = nodeMap.get(staffId);
    if (node && connectedAnime.size >= 2) {
      node._shared = true;
      node._sharedCount = connectedAnime.size;
    }
    if (node) {
      node._connectedTo = connectedAnime;
      node._roles = Array.from(staffRoles.get(staffId) || []).filter(Boolean);
      const perAnime = staffRolesByAnime.get(staffId);
      if (perAnime) {
        const obj: Record<string, string[]> = {};
        for (const [animeId, roles] of perAnime) {
          obj[animeId] = Array.from(roles).filter(Boolean);
        }
        node._rolesByAnime = obj;
      }
    }
  }

  // Filter: keep compared anime + shared staff + well-connected related anime
  const sharedStaffIds = new Set<string>();
  for (const [, node] of nodeMap) {
    if (node._shared) sharedStaffIds.add(String(node.id));
  }

  const keepIds = new Set<string>([...compareIds, ...sharedStaffIds]);

  const nonCompareAnimeConnections = new Map<string, number>();
  for (const link of links) {
    const sid = String(link.source);
    const tid = String(link.target);
    if (sharedStaffIds.has(sid) && !compareIds.has(tid) && tid.startsWith('anime-')) {
      nonCompareAnimeConnections.set(tid, (nonCompareAnimeConnections.get(tid) || 0) + 1);
    }
    if (sharedStaffIds.has(tid) && !compareIds.has(sid) && sid.startsWith('anime-')) {
      nonCompareAnimeConnections.set(sid, (nonCompareAnimeConnections.get(sid) || 0) + 1);
    }
  }

  const TARGET_MAX_RELATED = isMobileTouch ? 20 : 24;
  const FLOOR = 2;
  const counts = Array.from(nonCompareAnimeConnections.values());
  let threshold = FLOOR;
  if (counts.filter(c => c >= FLOOR).length > TARGET_MAX_RELATED) {
    const maxConn = Math.max(...counts, FLOOR);
    for (let t = FLOOR + 1; t <= maxConn; t++) {
      if (counts.filter(c => c >= t).length <= TARGET_MAX_RELATED) {
        threshold = t;
        break;
      }
      threshold = t;
    }
  }
  for (const [id, count] of nonCompareAnimeConnections) {
    if (count >= threshold) keepIds.add(id);
  }

  const filteredNodes = Array.from(nodeMap.values()).filter(n => keepIds.has(String(n.id)));
  const filteredLinks = links.filter(l => {
    const sid = String(l.source);
    const tid = String(l.target);
    return keepIds.has(sid) && keepIds.has(tid);
  });

  if (!useCategoryNodes.value) {
    return { nodes: filteredNodes, links: filteredLinks, categoryGroups: new Map<string, CategoryGroupNodeData>() };
  }

  // ── Category aggregation mode ──
  const staffNodes = filteredNodes.filter(n => n.type === 'staff') as MergedNode[];
  const nonStaffNodes = filteredNodes.filter(n => n.type !== 'staff');

  const groupDataByKey = new Map<string, CategoryGroupNodeData>();
  const staffIdToGroupKey = new Map<string, string>();

  for (const staff of staffNodes) {
    const cat = staff.category || 'other';
    const groupKey = CATEGORY_TO_GROUP[cat] || 'other';
    const groupDef = getGroupByKey(groupKey);
    const title = groupDef?.title_en || (groupKey === 'other' ? 'Other' : groupKey);
    if (!groupDataByKey.has(groupKey)) {
      groupDataByKey.set(groupKey, {
        key: groupKey,
        title,
        color: groupColors[groupKey] || groupColors.other,
        staff: [],
        connectedComparedAnime: new Set(),
        connectedOtherAnime: new Set(),
      });
    }
    groupDataByKey.get(groupKey)!.staff.push(staff);
    staffIdToGroupKey.set(String(staff.id), groupKey);
  }

  // Aggregate links: categoryNode ↔ anime
  // key: `${groupKey}|${animeId}` → { category (fine-grained, representative), roles: Set<string> }
  const aggLinks = new Map<
    string,
    { groupKey: string; animeId: string; roles: Set<string>; category: string; staffIds: Set<string> }
  >();

  for (const link of filteredLinks) {
    const sid = String(link.source);
    const tid = String(link.target);
    let staffId: string | null = null;
    let animeId: string | null = null;
    if (staffIdToGroupKey.has(sid) && tid.startsWith('anime-')) {
      staffId = sid;
      animeId = tid;
    } else if (staffIdToGroupKey.has(tid) && sid.startsWith('anime-')) {
      staffId = tid;
      animeId = sid;
    }
    if (!staffId || !animeId) continue;

    const groupKey = staffIdToGroupKey.get(staffId)!;
    const aggKey = `${groupKey}|${animeId}`;
    if (!aggLinks.has(aggKey)) {
      aggLinks.set(aggKey, {
        groupKey,
        animeId,
        roles: new Set<string>(),
        category: (link.category as string) || 'other',
        staffIds: new Set<string>(),
      });
    }
    const agg = aggLinks.get(aggKey)!;
    agg.staffIds.add(staffId);
    const roles = Array.isArray(link.role) ? link.role : link.role ? [link.role] : [];
    roles.forEach(r => {
      const cleaned = stripEpisodes(r);
      if (cleaned) agg.roles.add(cleaned);
    });

    const groupData = groupDataByKey.get(groupKey)!;
    if (compareIds.has(animeId)) groupData.connectedComparedAnime.add(animeId);
    else groupData.connectedOtherAnime.add(animeId);
  }

  // Build category nodes
  const categoryNodes: MergedNode[] = [];
  for (const [groupKey, g] of groupDataByKey) {
    categoryNodes.push({
      id: `category-${groupKey}`,
      type: 'category',
      label: `${g.title} (${g.staff.length})`,
      category: groupKey,
      _shared: true,
      _sharedCount: g.staff.length,
    } as MergedNode);
  }

  // Build aggregated links
  const aggregatedLinks: GraphLink[] = [];
  for (const [, agg] of aggLinks) {
    const roleLabel =
      agg.staffIds.size === 1 && agg.roles.size > 0
        ? Array.from(agg.roles).join(', ')
        : `${agg.staffIds.size} shared staff`;
    aggregatedLinks.push({
      source: `category-${agg.groupKey}`,
      target: agg.animeId,
      role: roleLabel,
      category: agg.category,
    } as GraphLink);
  }

  return {
    nodes: [...nonStaffNodes, ...categoryNodes],
    links: aggregatedLinks,
    categoryGroups: groupDataByKey,
  };
}

function nodeRadius(d: MergedNode) {
  if (d._compared) return 30;
  if (d.type === 'anime') return 25;
  if (d.type === 'category') return 28;
  return 20;
}

// ── Hover position calculation (matching GraphVisualization) ──

function calcHoverPosition(
  d: GraphNode,
  svgNode: SVGSVGElement,
  config: { cardWidth: number; cardHeight: number; nodeOffset: number; yOffset: number; minY?: number },
) {
  const transform = zoomTransform(svgNode);
  const screenX = d.x! * transform.k + transform.x;
  const screenY = d.y! * transform.k + transform.y;
  const containerWidth = graphRef.value?.clientWidth || 800;
  const containerHeight = graphRef.value?.clientHeight || 600;
  const edgePad = 8;
  const cardW = Math.min(config.cardWidth, containerWidth - 2 * edgePad);
  const cardH = Math.min(config.cardHeight, containerHeight - 2 * edgePad);

  let x = screenX + config.nodeOffset;
  if (x + cardW + edgePad > containerWidth) {
    x = screenX - config.nodeOffset - cardW;
  }
  x = Math.max(edgePad, Math.min(containerWidth - cardW - edgePad, x));

  const minY = Math.max(edgePad, config.minY ?? edgePad);
  const maxY = Math.max(minY, containerHeight - cardH - edgePad);
  const y = Math.max(minY, Math.min(maxY, screenY + config.yOffset));
  return { x, y };
}

const ANIME_HOVER_CONFIG = { cardWidth: 280, cardHeight: 450, nodeOffset: 40, yOffset: -100, minY: 245 };
const STAFF_HOVER_CONFIG = { cardWidth: 220, cardHeight: 140, nodeOffset: 30, yOffset: -60 };
const STAFF_OVERLAY_CONFIG = { cardWidth: 320, cardHeight: 560, nodeOffset: 24, yOffset: -80, minY: 8 };

// ── Category sort order ──

const CATEGORY_ORDER = [
  'direction',
  'writing',
  'character_design',
  'music',
  'key_animation',
  'art_direction',
  'sound_production',
  'animation_supervision',
  'visual_design',
  'opening_ending',
  'color_design',
  'photography',
  'cg',
  'editing',
  'episode_direction',
  'inbetween_animation',
  'production',
  'other',
];

const GROUP_ORDER = [
  'direction',
  'writing_story',
  'design',
  'music_op_ed',
  'animation',
  'art_color',
  'post_production',
  'sound',
  'production_group',
  'other',
];

// ── Render ──

/* eslint-disable @typescript-eslint/no-explicit-any -- d3 callback/event surfaces in this render path are dynamically shaped */
function renderGraph() {
  if (!graphRef.value) return;

  const { nodes, links, categoryGroups } = mergeGraphs();
  if (nodes.length === 0) return;

  // Clear previous
  select(graphRef.value).selectAll('*').remove();
  hoveredAnimeNode.value = null;
  hoveredStaffNode.value = null;
  hoveredEdgeLabel.value = null;
  hoveredEdgeCategory.value = null;
  clickedStaff.value = null;

  const container = graphRef.value;
  const width = container.clientWidth || 800;
  const height = isFullscreen.value && container.clientHeight > 100 ? container.clientHeight : 600;

  const svg = select(graphRef.value)
    .append('svg')
    .attr('width', width)
    .attr('height', height)
    .attr('viewBox', [0, 0, width, height])
    .style('text-rendering', 'optimizeLegibility')
    .style('-webkit-font-smoothing', 'antialiased')
    .on('click', () => {
      clickedStaff.value = null;
      clickedCategory.value = null;
    });

  const g = svg.append('g');

  // Zoom (matching GraphVisualization: scaleExtent, zooming class for perf)
  let zoomEndTimer: ReturnType<typeof setTimeout> | null = null;
  const svgNode = svg.node()!;
  const zoom = (d3Zoom() as any).scaleExtent([0.1, 4]).on('zoom', (event: any) => {
    g.attr('transform', event.transform);
    if (!svgNode.classList.contains('zooming')) {
      svgNode.classList.add('zooming');
    }
    if (zoomEndTimer) clearTimeout(zoomEndTimer);
    zoomEndTimer = setTimeout(() => {
      svgNode.classList.remove('zooming');
    }, 200);
  });

  (zoom as any)(svg);

  // ── Static layout: compared anime on left, shared staff in center, related anime on right ──
  // Matching GraphVisualization's columnar layout with multi-column overflow
  const compareIds = new Set(props.animeList.map(a => `anime-${a.anilistId}`));
  const comparedNodes = nodes.filter(n => compareIds.has(String(n.id))) as MergedNode[];
  const sharedStaffNodes = (nodes.filter(n => (n as MergedNode)._shared && n.type !== 'category') as MergedNode[]).sort(
    (a, b) => {
      const aCat = a.category || 'other';
      const bCat = b.category || 'other';
      const ai = CATEGORY_ORDER.indexOf(aCat);
      const bi = CATEGORY_ORDER.indexOf(bCat);
      if (ai !== bi) return ai - bi;
      return (b._sharedCount || 0) - (a._sharedCount || 0);
    },
  );
  const categoryAggNodes = (nodes.filter(n => n.type === 'category') as MergedNode[]).sort((a, b) => {
    const ai = GROUP_ORDER.indexOf(a.category || 'other');
    const bi = GROUP_ORDER.indexOf(b.category || 'other');
    return ai - bi;
  });
  const centerColumnNodes: MergedNode[] = categoryAggNodes.length > 0 ? categoryAggNodes : sharedStaffNodes;
  const otherAnimeNodes = nodes.filter(n => n.type === 'anime' && !compareIds.has(String(n.id)));

  const padding = 100;
  const nodeSpacing = 78;

  // Compared anime: left column (vertically centered, like GraphVisualization's center node)
  const comparedX = padding;
  const compareTotalHeight = comparedNodes.length * nodeSpacing;
  const compareStartY = (height - compareTotalHeight) / 2 + nodeSpacing / 2;
  comparedNodes.forEach((node, i) => {
    node.x = comparedX;
    node.y = compareStartY + i * nodeSpacing;
  });

  // Shared staff: center column, sorted by category (matching GraphVisualization's staff column)
  const minStaffX = padding + 150;
  const staffX = Math.max(width * 0.4, minStaffX);
  const staffTotalHeight = centerColumnNodes.length * nodeSpacing;
  const staffStartY = (height - staffTotalHeight) / 2 + nodeSpacing / 2;
  centerColumnNodes.forEach((node, i) => {
    node.x = staffX;
    node.y = staffStartY + i * nodeSpacing;
  });

  // Other related anime: right column(s) with multi-column overflow (matching GraphVisualization)
  if (otherAnimeNodes.length > 0) {
    const minAnimeStartX = centerColumnNodes.length > 0 ? staffX + 150 : padding + 200;
    const animeStartX =
      centerColumnNodes.length > 0 ? Math.max(width * 0.65, minAnimeStartX) : Math.max(width * 0.35, minAnimeStartX);
    const animeEndX = Math.max(width - padding, animeStartX + 50);

    const minAnimeVerticalSpacing = 88; // Node + label + breathing room to avoid title overlap

    // Max rows constrained by staff column height
    let maxRows: number;
    if (centerColumnNodes.length > 0) {
      maxRows = Math.max(10, Math.floor(staffTotalHeight / minAnimeVerticalSpacing));
    } else {
      maxRows = Math.max(1, Math.floor((height - 2 * padding) / minAnimeVerticalSpacing));
    }

    const columnsNeeded = Math.ceil(otherAnimeNodes.length / maxRows);
    const columnSpacing = 220;

    // Check if last column can decompress
    const lastColumnItems = otherAnimeNodes.length % maxRows || maxRows;
    const lastColumnHeight = lastColumnItems * minAnimeVerticalSpacing;
    const canDecompress = lastColumnHeight * 0.1 <= height;

    otherAnimeNodes.forEach((node, i) => {
      const col = Math.floor(i / maxRows);
      const row = i % maxRows;

      // X position
      node.x = columnsNeeded === 1 ? animeEndX : animeStartX + col * columnSpacing;

      // Y position (matching GraphVisualization's centering logic)
      const itemsInColumn = Math.min(maxRows, otherAnimeNodes.length - col * maxRows);
      const isPartialColumn = itemsInColumn < maxRows;
      const fullColumnHeight = maxRows * minAnimeVerticalSpacing;
      const columnCenterY = height / 2;

      if (canDecompress && isPartialColumn) {
        const columnStartY = columnCenterY - fullColumnHeight / 2 + minAnimeVerticalSpacing / 2;
        const columnEndY = columnCenterY + fullColumnHeight / 2 - minAnimeVerticalSpacing / 2;
        if (itemsInColumn === 1) {
          node.y = columnCenterY;
        } else {
          const spacing = (columnEndY - columnStartY) / (itemsInColumn - 1);
          node.y = columnStartY + row * spacing;
        }
      } else {
        const columnHeight = itemsInColumn * minAnimeVerticalSpacing;
        const columnStartY = columnCenterY - columnHeight / 2 + minAnimeVerticalSpacing / 2;
        node.y = columnStartY + row * minAnimeVerticalSpacing;
      }
    });
  }

  // Node lookup
  const nodeById = new Map(nodes.map(n => [String(n.id), n]));

  // ── Draw links ──
  const linkElements = g.append('g').selectAll('g').data(links).join('g').attr('class', 'graph-link-group');

  linkElements
    .append('line')
    .attr('x1', (d: any) => nodeById.get(String(d.source))?.x || 0)
    .attr('y1', (d: any) => nodeById.get(String(d.source))?.y || 0)
    .attr('x2', (d: any) => nodeById.get(String(d.target))?.x || 0)
    .attr('y2', (d: any) => nodeById.get(String(d.target))?.y || 0)
    .attr('fill', 'none')
    .attr('stroke', (d: any) => categoryColors[d.category || 'other'])
    .style('stroke-opacity', 0.6)
    .attr('stroke-width', 2)
    .attr('class', 'graph-link');

  // Wider invisible hit area for hover
  linkElements
    .append('line')
    .attr('x1', (d: any) => nodeById.get(String(d.source))?.x || 0)
    .attr('y1', (d: any) => nodeById.get(String(d.source))?.y || 0)
    .attr('x2', (d: any) => nodeById.get(String(d.target))?.x || 0)
    .attr('y2', (d: any) => nodeById.get(String(d.target))?.y || 0)
    .attr('stroke', 'transparent')
    .attr('stroke-width', 10)
    .style('pointer-events', 'stroke');

  const getEdgeLabel = (d: any) => {
    const roles = Array.isArray(d.role)
      ? d.role.map(stripEpisodes).filter(Boolean)
      : d.role
        ? [stripEpisodes(d.role)]
        : [];
    return roles.join(', ') || 'Unknown Role';
  };

  linkElements
    .on('mouseenter', function (this: Element, _event: any, d: any) {
      select(this).select('.graph-link').attr('stroke-width', 4).style('stroke-opacity', 1);

      hoveredEdgeCategory.value = d.category || 'other';
      hoveredEdgeLabel.value = getEdgeLabel(d);
    })
    .on('mouseleave', function (this: Element) {
      select(this).select('.graph-link').attr('stroke-width', 2).style('stroke-opacity', 0.6);

      hoveredEdgeLabel.value = null;
      hoveredEdgeCategory.value = null;
    });

  // ── Defs: image patterns (objectBoundingBox, matching GraphVisualization) ──
  const defs = svg.append('defs');

  nodes.forEach(d => {
    if (d.image) {
      const patternId = `cg-img-${String(d.id).replace(/[^a-zA-Z0-9]/g, '_')}`;
      const pattern = defs
        .append('pattern')
        .attr('id', patternId)
        .attr('width', 1)
        .attr('height', 1)
        .attr('patternContentUnits', 'objectBoundingBox');
      const fullImage = d.image;
      pattern
        .append('image')
        .attr('xlink:href', toMediumImageVariant(fullImage))
        .attr('width', 1)
        .attr('height', 1)
        .attr('preserveAspectRatio', 'xMidYMid slice')
        .on('error', function (this: Element) {
          // A few images only exist at /large/ — fall back to the original URL
          const el = select(this);
          if (el.attr('xlink:href') !== fullImage) el.attr('xlink:href', fullImage);
        });
    }
  });

  // ── Draw nodes ──
  const node = g.append('g').selectAll('g').data(nodes).join('g');

  // Background circles (matching GraphVisualization: white bg for images, colored otherwise)
  node
    .append('circle')
    .attr('r', (d: any) => nodeRadius(d))
    .attr('fill', (d: any) => {
      if (d.image) return '#ffffff';
      if (d._compared) return COMPARE_ANIME_COLORS[d._compareIndex % COMPARE_ANIME_COLORS.length];
      if (d.type === 'category') return groupColors[d.category || 'other'] || groupColors.other;
      if (d._shared) return '#ff9800';
      if (d.type === 'anime') return '#4caf50';
      return categoryColors[d.category || 'other'];
    })
    .attr('stroke-width', (d: any) => (d._compared ? 3 : 2));

  // Image-filled circles on top
  node
    .filter((d: any) => !!d.image)
    .append('circle')
    .attr('r', (d: any) => nodeRadius(d))
    .attr('fill', (d: any) => {
      const patternId = `cg-img-${String(d.id).replace(/[^a-zA-Z0-9]/g, '_')}`;
      return `url(#${patternId})`;
    });

  // Labels (matching GraphVisualization: iOS SVG stroke, otherwise CSS text-shadow)
  const labelText = (d: any) => {
    const label = d.label || '';
    if (d.type === 'anime' && label.length > 30) return label.substring(0, 27) + '...';
    return label;
  };
  const labelY = (d: any) => {
    if (d._compared) return 45;
    if (d.type === 'anime') return 40;
    return 35;
  };

  const labelAttrs: Record<string, string> = {
    x: '0',
    'text-anchor': 'middle',
    'font-size': '13px',
    'font-family': '-apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif',
    'font-weight': '700',
  };

  if (isIOSWebKit) {
    // SVG stroke technique (two text elements per node)
    node
      .append('text')
      .text(labelText)
      .attr('y', labelY)
      .attr('fill', 'white')
      .attr('stroke', 'white')
      .attr('stroke-width', 4)
      .attr('stroke-linejoin', 'round')
      .style('pointer-events', 'none')
      .each(function (this: Element) {
        const el = select(this);
        Object.entries(labelAttrs).forEach(([k, v]) => el.attr(k, v));
      });

    node
      .append('text')
      .text(labelText)
      .attr('y', labelY)
      .attr('fill', '#111')
      .style('pointer-events', 'none')
      .each(function (this: Element) {
        const el = select(this);
        Object.entries(labelAttrs).forEach(([k, v]) => el.attr(k, v));
      });
  } else {
    node
      .append('text')
      .text(labelText)
      .attr('x', 0)
      .attr('y', labelY)
      .attr('text-anchor', 'middle')
      .attr('font-size', '13px')
      .attr('font-family', '-apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif')
      .attr('fill', '#111')
      .attr('font-weight', '700')
      .style('text-shadow', '0 0 3px white, 0 0 3px white')
      .style('pointer-events', 'none');
  }

  // Shared staff badge
  node
    .filter((d: any) => d._shared && d.type !== 'category')
    .append('circle')
    .attr('cx', (d: any) => nodeRadius(d) - 4)
    .attr('cy', (d: any) => -nodeRadius(d) + 4)
    .attr('r', 7)
    .attr('fill', '#ff9800')
    .attr('stroke', '#fff')
    .attr('stroke-width', 1.5);

  node
    .filter((d: any) => d._shared && d.type !== 'category')
    .append('text')
    .attr('x', (d: any) => nodeRadius(d) - 4)
    .attr('y', (d: any) => -nodeRadius(d) + 7.5)
    .attr('text-anchor', 'middle')
    .attr('fill', '#fff')
    .attr('font-size', '9px')
    .attr('font-weight', 'bold')
    .style('pointer-events', 'none')
    .text((d: any) => d._sharedCount);

  // ── Drag + click (matching GraphVisualization) ──
  let dragStartX = 0;
  let dragStartY = 0;
  let hasDragged = false;

  const linkSelection = g.selectAll('.graph-link-group');

  node.call(
    (drag() as any)
      .on('start', function (this: Element, event: any) {
        select(this).raise();
        dragStartX = event.x;
        dragStartY = event.y;
        hasDragged = false;
      })
      .on('drag', function (this: Element, event: any, d: any) {
        const dx = event.x - dragStartX;
        const dy = event.y - dragStartY;
        if (Math.abs(dx) > 5 || Math.abs(dy) > 5) hasDragged = true;

        d.x = event.x;
        d.y = event.y;
        select(this).attr('transform', `translate(${d.x},${d.y})`);

        // Update connected links (both visible and hit-area lines)
        linkSelection
          .filter((l: any) => {
            const sourceId = typeof l.source === 'object' ? l.source.id : l.source;
            const targetId = typeof l.target === 'object' ? l.target.id : l.target;
            return sourceId === d.id || targetId === d.id;
          })
          .selectAll('line')
          .attr('x1', function (this: SVGLineElement) {
            const l = select(this.parentNode!).datum() as any;
            return nodeById.get(String(l.source))?.x || 0;
          })
          .attr('y1', function (this: SVGLineElement) {
            const l = select(this.parentNode!).datum() as any;
            return nodeById.get(String(l.source))?.y || 0;
          })
          .attr('x2', function (this: SVGLineElement) {
            const l = select(this.parentNode!).datum() as any;
            return nodeById.get(String(l.target))?.x || 0;
          })
          .attr('y2', function (this: SVGLineElement) {
            const l = select(this.parentNode!).datum() as any;
            return nodeById.get(String(l.target))?.y || 0;
          });
      })
      .on('end', function (_event: any, d: any) {
        if (!hasDragged) {
          const id = String(d.id);
          if (d.type === 'anime') {
            router.push(`/anime/${id.replace('anime-', '')}`);
          } else if (d.type === 'staff') {
            if (d._shared) {
              const pos = calcHoverPosition(d, svgNode, STAFF_OVERLAY_CONFIG);
              clickedStaff.value = { node: d, ...pos };
              hoveredStaffNode.value = null;
            } else {
              router.push(`/staff/${id.replace('staff-', '')}`);
            }
          } else if (d.type === 'category') {
            const groupKey = d.category || 'other';
            const group = categoryGroups?.get(groupKey);
            if (group) {
              const pos = calcHoverPosition(d, svgNode, STAFF_OVERLAY_CONFIG);
              clickedCategory.value = { node: d, ...pos, group };
              clickedStaff.value = null;
            }
          }
        }
      }),
  );

  node.on('click', function (event: any) {
    event.stopPropagation();
  });

  // ── Hover: anime nodes ──
  node
    .filter((d: any) => d.type === 'anime')
    .selectAll('circle')
    .on('mouseenter', function (_event: any, d: any) {
      const pos = calcHoverPosition(d, svgNode, ANIME_HOVER_CONFIG);
      hoveredAnimeNode.value = { node: d, ...pos };
    })
    .on('mouseleave', function () {
      hoveredAnimeNode.value = null;
    })
    .on('mousemove', function (_event: any, d: any) {
      if (hoveredAnimeNode.value?.node.id === d.id) {
        const pos = calcHoverPosition(d, svgNode, ANIME_HOVER_CONFIG);
        hoveredAnimeNode.value = { node: d, ...pos };
      }
    });

  // ── Hover: staff nodes ──
  node
    .filter((d: any) => d.type === 'staff')
    .selectAll('circle')
    .on('mouseenter', function (_event: any, d: any) {
      const pos = calcHoverPosition(d, svgNode, STAFF_HOVER_CONFIG);
      hoveredStaffNode.value = {
        node: d,
        ...pos,
        roles: (d as MergedNode)._roles || [],
      };
    })
    .on('mouseleave', function () {
      hoveredStaffNode.value = null;
    })
    .on('mousemove', function (_event: any, d: any) {
      if (hoveredStaffNode.value?.node.id === d.id) {
        const pos = calcHoverPosition(d, svgNode, STAFF_HOVER_CONFIG);
        hoveredStaffNode.value = {
          node: d,
          ...pos,
          roles: (d as MergedNode)._roles || [],
        };
      }
    });

  // ── Position nodes + auto-fit ──
  node.attr('transform', (d: any) => `translate(${d.x},${d.y})`).style('cursor', 'pointer');

  // Auto-fit zoom (matching GraphVisualization's bounding box approach)
  if (nodes.length > 0) {
    const labelPadding = 50; // Space for labels below nodes
    const nodePadding = 28; // Node radius
    const margin = 24;

    let minX = Infinity,
      maxX = -Infinity,
      minY = Infinity,
      maxY = -Infinity;
    nodes.forEach(n => {
      if (n.x !== undefined && n.y !== undefined) {
        minX = Math.min(minX, n.x - nodePadding);
        maxX = Math.max(maxX, n.x + nodePadding);
        minY = Math.min(minY, n.y - nodePadding);
        maxY = Math.max(maxY, n.y + labelPadding);
      }
    });

    minX -= margin;
    maxX += margin;
    minY -= margin;
    maxY += margin;

    const contentWidth = maxX - minX;
    const contentHeight = maxY - minY;

    const scaleX = width / contentWidth;
    const scaleY = height / contentHeight;
    const scale = Math.min(scaleX, scaleY, 1.4); // Cap zoom-in so tiny graphs don't balloon

    const contentCenterX = (minX + maxX) / 2;
    const contentCenterY = (minY + maxY) / 2;
    const translateX = width / 2 - contentCenterX * scale;
    const translateY = height / 2 - contentCenterY * scale;

    const initialTransform = zoomIdentity.translate(translateX, translateY).scale(scale);
    zoom.transform(svg, initialTransform);
  }
}
/* eslint-enable @typescript-eslint/no-explicit-any */

let resizeObserver: ResizeObserver | null = null;

onMounted(() => {
  nextTick(() => renderGraph());
  if (graphRef.value) {
    resizeObserver = new ResizeObserver(() => renderGraph());
    resizeObserver.observe(graphRef.value);
  }
  document.addEventListener('fullscreenchange', handleFullscreenChange);
});

onBeforeUnmount(() => {
  resizeObserver?.disconnect();
  document.removeEventListener('fullscreenchange', handleFullscreenChange);
  if (isFullscreen.value && isMobileTouch && graphContainer.value) {
    graphContainer.value.classList.remove('mobile-fullscreen');
    document.body.style.overflow = '';
  }
});

watch(
  () => [props.animeList, props.graphDataMap],
  () => {
    nextTick(() => renderGraph());
  },
  { deep: true },
);

watch(useCategoryNodes, () => {
  clickedStaff.value = null;
  clickedCategory.value = null;
  nextTick(() => renderGraph());
});
</script>

<style scoped>
.compare-graph-wrapper {
  position: relative;
  width: 100%;
}

.compare-graph-container {
  width: 100%;
  height: 600px;
  border: 1px solid var(--color-primary-border);
  border-radius: 4px;
  position: relative;
  background: #fafafa;
  touch-action: none;
}

.graph-menu-list__switch-row {
  padding: 4px 16px 8px;
}

.graph-menu-list__switch-row :deep(.v-selection-control) {
  min-height: 32px;
}

.compare-graph-controls {
  position: absolute;
  top: 12px;
  right: 12px;
  display: flex;
  gap: 8px;
  z-index: 10;
}

.compare-graph-wrapper:fullscreen {
  background: #fafafa;
  padding: 0;
}

.compare-graph-wrapper:fullscreen .compare-graph-container {
  height: 100vh;
  border: none;
  border-radius: 0;
}

.compare-graph-wrapper.mobile-fullscreen {
  position: fixed;
  top: 0;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 2000;
  background: #fafafa;
}

.compare-graph-wrapper.mobile-fullscreen .compare-graph-container {
  height: 100vh;
  border: none;
  border-radius: 0;
}

.compare-graph-container :deep(svg) {
  user-select: none;
  -webkit-user-select: none;
}

/* Suppress expensive SVG filters during active zoom for performance */
.compare-graph-container :deep(svg.zooming) * {
  filter: none !important;
  transition: none !important;
}

.compare-graph-container :deep(circle),
.compare-graph-container :deep(rect) {
  stroke: var(--color-node-outline);
}

.compare-hover-preview {
  position: absolute;
  z-index: 30;
  pointer-events: none;
  transform: translate(0, -50%);
}

.graph-edge-label {
  position: absolute;
  top: 12px;
  left: 45%;
  transform: translateX(-50%);
  z-index: 20;
  background: #fafafa;
  padding: 12px 24px;
  border-radius: 6px;
  border: 2px solid var(--color-primary);
  box-shadow: var(--shadow-sm);
  font-size: 14px;
  font-weight: bold;
  color: #1a1a1a;
  max-width: 90%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  pointer-events: none;
}

.staff-overlay {
  position: absolute;
  z-index: 40;
  pointer-events: auto;
}

.staff-click-card {
  position: relative;
  width: 320px;
  max-width: calc(100% - 16px);
  max-height: min(560px, 80vh);
  display: flex;
  flex-direction: column;
  box-shadow: var(--shadow-glow);
}

.staff-click-card__close {
  position: absolute;
  top: 6px;
  right: 6px;
  z-index: 1;
}

.staff-click-card__header {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px 14px;
}

.staff-click-card__avatar {
  flex-shrink: 0;
}

.staff-click-card__info {
  min-width: 0;
  flex: 1;
  padding-right: 28px;
}

.staff-click-card__name {
  font-size: 0.95rem;
  font-weight: 700;
  line-height: 1.25;
  word-wrap: break-word;
}

.staff-click-card__category {
  margin-top: 4px;
  padding-left: 8px;
  border-left: 3px solid;
  font-size: 0.72rem;
  font-weight: 600;
  color: rgba(var(--v-theme-on-surface), 0.75);
}

.staff-click-card__shared-header {
  padding: 8px 14px 4px;
  font-size: 0.72rem;
  font-weight: 600;
  color: rgba(var(--v-theme-on-surface), 0.6);
  text-transform: uppercase;
  letter-spacing: 0.04em;
}

.staff-click-card__shared-count {
  color: var(--color-primary);
}

.staff-click-card__anime-list {
  overflow-y: auto;
  padding: 4px 10px 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.staff-click-card__anime-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 6px 8px;
  border-radius: 8px;
  text-decoration: none;
  color: inherit;
  transition: background 0.15s ease;
}

.staff-click-card__anime-row:hover {
  background: rgba(125, 125, 125, 0.12);
}

.staff-click-card__anime-body {
  min-width: 0;
  flex: 1;
}

.staff-click-card__anime-title {
  font-size: 0.82rem;
  font-weight: 600;
  line-height: 1.3;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.staff-click-card__role-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-top: 4px;
}

.staff-click-card__role-chip {
  font-size: 0.68rem;
}

.staff-click-card__subtext {
  font-size: 0.75rem;
  color: rgba(var(--v-theme-on-surface), 0.6);
  margin-top: 2px;
}

.category-color-swatch {
  width: 14px;
  height: 56px;
  border-radius: 4px;
  flex-shrink: 0;
}

.category-staff-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px;
  border-radius: 8px;
  transition: background 0.15s ease;
}

.category-staff-row:hover {
  background: rgba(125, 125, 125, 0.08);
}

.category-staff-row__main {
  display: flex;
  align-items: center;
  gap: 10px;
  text-decoration: none;
  color: inherit;
  min-width: 0;
}

.category-staff-row__body {
  min-width: 0;
  flex: 1;
}

.category-staff-row__name {
  font-size: 0.85rem;
  font-weight: 600;
  line-height: 1.2;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.category-staff-row__count {
  font-size: 0.7rem;
  color: rgba(var(--v-theme-on-surface), 0.55);
  margin-top: 2px;
}

.category-staff-row__anime-thumbs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  padding-left: 42px;
}

.category-staff-row__thumb {
  display: inline-flex;
  padding: 2px;
  border: 2px solid transparent;
  border-radius: 6px;
  transition: transform 0.15s ease;
}

.category-staff-row__thumb:hover {
  transform: scale(1.08);
}

.fade-hover-enter-active,
.fade-hover-leave-active {
  transition: opacity 0.15s;
}

.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.15s;
}

.fade-hover-enter-from,
.fade-hover-leave-to {
  opacity: 0;
}

.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}

.group-color-dot {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  flex-shrink: 0;
}

.shared-staff-list {
  max-height: 600px;
  overflow-y: auto;
}

.staff-roles-scroll {
  overflow-x: auto;
  overflow-y: hidden;
  white-space: nowrap;
  scrollbar-width: thin;
}
</style>
