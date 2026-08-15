<template>
  <v-app>
    <AppBar />

    <v-main>
      <v-container fluid>
        <!-- Page Header -->
        <ViewToolbar>
          <template #left>
            <div class="page-title-section">
              <div class="d-flex align-center">
                <v-icon color="primary" size="28" class="mr-2">mdi-heart</v-icon>
                <h1 class="text-h5 font-weight-bold mb-0">Favorites & Lists</h1>
              </div>
              <p class="text-caption text-medium-emphasis ml-9 mb-0">Your curated collections of anime</p>
            </div>
          </template>
          <template v-if="isAuthenticated" #right>
            <v-btn color="primary" variant="flat" size="small" @click="showCreateListDialog = true">
              <v-icon start>mdi-plus</v-icon>
              Create List
            </v-btn>
          </template>
        </ViewToolbar>

        <!-- Auth Loading State -->
        <v-row v-if="authLoading">
          <v-col cols="12" class="text-center py-12">
            <v-progress-circular indeterminate color="primary" size="64" />
          </v-col>
        </v-row>

        <!-- Not Logged In State -->
        <v-row v-else-if="!isAuthenticated">
          <v-col cols="12" class="text-center py-12">
            <v-icon size="80" color="grey">mdi-account-lock</v-icon>
            <h2 class="text-h4 mt-4">Login Required</h2>
            <p class="text-h6 text-medium-emphasis mt-2">
              Please log in with Google to access your favorites and lists
            </p>
            <AuthButton class="mt-4" />
          </v-col>
        </v-row>

        <!-- Tabs for Favorites and Lists -->
        <template v-else>
          <v-tabs v-model="activeTab" color="primary" class="mb-6">
            <v-tab value="favorites">
              <v-icon start>mdi-heart</v-icon>
              Favorites
              <v-chip v-if="favoritesList" size="small" class="ml-2">
                {{ favoritesList.itemCount || 0 }}
              </v-chip>
            </v-tab>
            <v-tab v-for="list in customLists" :key="list.id" :value="`list-${list.id}`">
              <v-icon start>mdi-bookmark</v-icon>
              {{ list.name }}
              <v-chip v-if="list.itemCount !== undefined" size="small" class="ml-2">
                {{ list.itemCount }}
              </v-chip>
            </v-tab>
          </v-tabs>

          <!-- Sort / Filter / Card Size controls (apply to the active tab) -->
          <template v-if="activeItems.length > 0">
            <ViewToolbar
              v-model:card-size="cardSize"
              v-model:sort-by="currentSort"
              :sort-order="sortOrder"
              :sort-options="displaySortOptions"
              :show-sort="true"
              @toggle-sort-order="toggleSortOrder"
            >
              <template #left>
                <div class="d-flex align-center flex-wrap" style="gap: 8px">
                  <!-- Format Filter -->
                  <v-select
                    v-if="availableFormats.length > 1"
                    v-model="selectedFormat"
                    :items="[{ value: '', title: 'All Formats' }, ...availableFormats]"
                    item-value="value"
                    item-title="title"
                    label="Format"
                    variant="outlined"
                    density="compact"
                    hide-details
                    style="min-width: 115px; max-width: 150px"
                  />

                  <!-- Era Filter -->
                  <v-select
                    v-model="selectedEra"
                    :items="eraOptions"
                    label="Era"
                    clearable
                    variant="outlined"
                    density="compact"
                    hide-details
                    style="min-width: 145px; max-width: 180px"
                  />

                  <!-- Custom Year Range -->
                  <template v-if="selectedEra === 'custom'">
                    <v-text-field
                      v-model.number="customYearMin"
                      label="Year From"
                      type="number"
                      variant="outlined"
                      density="compact"
                      hide-details
                      :min="1940"
                      :max="2030"
                      style="min-width: 110px; max-width: 120px"
                    />
                    <v-text-field
                      v-model.number="customYearMax"
                      label="Year To"
                      type="number"
                      variant="outlined"
                      density="compact"
                      hide-details
                      :min="1940"
                      :max="2030"
                      style="min-width: 110px; max-width: 120px"
                    />
                  </template>

                  <!-- Genres (include) -->
                  <v-autocomplete
                    v-if="availableGenres.length > 0"
                    v-model="selectedGenres"
                    :items="includeGenreItems"
                    label="Genres"
                    autocomplete="off"
                    variant="outlined"
                    density="compact"
                    multiple
                    chips
                    closable-chips
                    clearable
                    hide-details
                    style="min-width: 180px; max-width: 250px"
                  >
                    <template #chip="{ props: chipProps, item }">
                      <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                    </template>
                  </v-autocomplete>

                  <!-- Tags (include) -->
                  <v-autocomplete
                    v-if="availableTags.length > 0"
                    v-model="selectedTags"
                    :items="includeTagItems"
                    label="Tags"
                    autocomplete="off"
                    variant="outlined"
                    density="compact"
                    multiple
                    chips
                    closable-chips
                    clearable
                    hide-details
                    style="min-width: 180px; max-width: 250px"
                  >
                    <template #chip="{ props: chipProps, item }">
                      <v-chip v-bind="chipProps" :text="item.title" size="small" color="primary" />
                    </template>
                  </v-autocomplete>

                  <!-- Filters: dropdown menu on desktop (excludes + advanced), button on mobile -->
                  <v-menu
                    v-if="!mobile"
                    v-model="filtersOpen"
                    :close-on-content-click="false"
                    location="bottom end"
                    offset="8"
                  >
                    <template #activator="{ props: menuProps }">
                      <v-btn
                        v-bind="menuProps"
                        variant="outlined"
                        color="primary"
                        density="compact"
                        class="flex-shrink-0"
                      >
                        <v-icon start>mdi-tune-variant</v-icon>
                        Filters<template v-if="panelFilterCount"> ({{ panelFilterCount }})</template>
                      </v-btn>
                    </template>
                    <v-card width="400" max-width="92vw" class="filter-menu-card">
                      <v-card-text>
                        <FilterPanel
                          v-model:exclude-genres="excludedGenres"
                          v-model:exclude-tags="excludedTags"
                          v-model:season="selectedSeason"
                          v-model:score="scoreRange"
                          v-model:episodes-min="episodesMin"
                          v-model:episodes-max="episodesMax"
                          :available-genres="availableGenres"
                          :available-tags="availableTags"
                        />
                      </v-card-text>
                    </v-card>
                  </v-menu>
                  <v-btn
                    v-else
                    variant="outlined"
                    color="primary"
                    density="compact"
                    class="flex-shrink-0"
                    @click="filtersOpen = true"
                  >
                    <v-icon start>mdi-tune-variant</v-icon>
                    Filters<template v-if="panelFilterCount"> ({{ panelFilterCount }})</template>
                  </v-btn>
                </div>
              </template>

              <template #right>
                <v-btn
                  v-if="selectMode && selectCount > 0"
                  color="error"
                  variant="flat"
                  size="small"
                  :loading="removingItems"
                  @click="removeSelectedActive"
                >
                  <v-icon start>mdi-delete</v-icon>
                  Remove Selected ({{ selectCount }})
                </v-btn>
                <v-btn
                  :color="selectMode ? 'primary' : undefined"
                  :variant="selectMode ? 'flat' : 'outlined'"
                  size="small"
                  @click="toggleSelectMode"
                >
                  <v-icon start>{{ selectMode ? 'mdi-check-circle' : 'mdi-checkbox-multiple-marked-outline' }}</v-icon>
                  {{ selectMode ? 'Done' : 'Select' }}
                </v-btn>
              </template>
            </ViewToolbar>

            <!-- Mobile filter dialog (fullscreen; excludes + advanced) -->
            <v-dialog
              v-if="mobile"
              v-model="filtersOpen"
              fullscreen
              :scrim="false"
              transition="dialog-bottom-transition"
            >
              <v-card class="mobile-filter-card">
                <v-toolbar density="comfortable" color="surface">
                  <v-btn icon="mdi-close" @click="filtersOpen = false" />
                  <span class="text-h6">Filters</span>
                  <v-spacer />
                  <v-btn v-if="hasActiveFilters" variant="text" color="error" @click="clearAllFilters">Clear</v-btn>
                </v-toolbar>
                <v-card-text class="filter-sheet-body">
                  <FilterPanel
                    v-model:exclude-genres="excludedGenres"
                    v-model:exclude-tags="excludedTags"
                    v-model:season="selectedSeason"
                    v-model:score="scoreRange"
                    v-model:episodes-min="episodesMin"
                    v-model:episodes-max="episodesMax"
                    :available-genres="availableGenres"
                    :available-tags="availableTags"
                  />
                </v-card-text>
                <v-divider />
                <div class="pa-3">
                  <v-btn block color="primary" size="large" @click="filtersOpen = false">Show results</v-btn>
                </div>
              </v-card>
            </v-dialog>

            <!-- Active filters summary (chips for every active dimension, individually removable) -->
            <ActiveFilters
              :has-filters="hasActiveFilters"
              :summary="activeFilterSummary"
              class="mt-2 mb-4"
              @clear-all="clearAllFilters"
            >
              <v-chip v-if="selectedEra" size="small" closable class="mr-1 mb-1" @click:close="removeFilter('era')">
                {{ eraLabel(selectedEra) }}
              </v-chip>
              <v-chip
                v-for="g in selectedGenres"
                :key="`g-${g}`"
                size="small"
                color="primary"
                variant="tonal"
                closable
                class="mr-1 mb-1"
                @click:close="removeGenre(g)"
              >
                {{ g }}
              </v-chip>
              <v-chip
                v-for="t in selectedTags"
                :key="`t-${t}`"
                size="small"
                color="primary"
                variant="tonal"
                closable
                class="mr-1 mb-1"
                @click:close="removeTag(t)"
              >
                {{ t }}
              </v-chip>
              <v-chip
                v-for="g in excludedGenres"
                :key="`xg-${g}`"
                size="small"
                color="error"
                variant="tonal"
                closable
                class="mr-1 mb-1"
                @click:close="removeExcludeGenre(g)"
              >
                <v-icon start size="x-small">mdi-cancel</v-icon>
                {{ g }}
              </v-chip>
              <v-chip
                v-for="t in excludedTags"
                :key="`xt-${t}`"
                size="small"
                color="error"
                variant="tonal"
                closable
                class="mr-1 mb-1"
                @click:close="removeExcludeTag(t)"
              >
                <v-icon start size="x-small">mdi-cancel</v-icon>
                {{ t }}
              </v-chip>
              <v-chip
                v-if="selectedSeason"
                size="small"
                closable
                class="mr-1 mb-1"
                @click:close="removeFilter('season')"
              >
                {{ seasonLabel(selectedSeason) }}
              </v-chip>
              <v-chip v-if="scoreChanged" size="small" closable class="mr-1 mb-1" @click:close="removeFilter('score')">
                Score {{ scoreRange[0] }}–{{ scoreRange[1] }}
              </v-chip>
              <v-chip
                v-if="episodesMin || episodesMax"
                size="small"
                closable
                class="mr-1 mb-1"
                @click:close="removeFilter('episodes')"
              >
                Eps {{ episodesMin || 0 }}–{{ episodesMax || '∞' }}
              </v-chip>
            </ActiveFilters>
          </template>

          <v-window v-model="activeTab">
            <!-- Favorites Tab -->
            <v-window-item value="favorites">
              <div
                v-if="favoritesList"
                class="mb-4 d-flex flex-column flex-sm-row align-start align-sm-center justify-space-between ga-2"
              >
                <div>
                  <h2 class="text-h6 text-sm-h5">{{ favoritesList.name }}</h2>
                  <p class="text-body-2 text-medium-emphasis">
                    {{ favoritesList.description }}
                  </p>
                </div>
                <div class="d-flex ga-1 flex-wrap">
                  <!-- Privacy Toggle -->
                  <v-btn
                    :color="favoritesList.isPublic ? 'success' : 'grey'"
                    variant="tonal"
                    size="small"
                    @click="toggleListPrivacy(favoritesList)"
                  >
                    <v-icon start>{{ favoritesList.isPublic ? 'mdi-earth' : 'mdi-lock' }}</v-icon>
                    <span class="d-none d-sm-inline">{{ favoritesList.isPublic ? 'Public' : 'Private' }}</span>
                  </v-btn>

                  <!-- Share Button -->
                  <v-btn
                    v-if="favoritesList.isPublic && favoritesList.shareToken"
                    variant="tonal"
                    size="small"
                    @click="copyShareLink(favoritesList)"
                  >
                    <v-icon start>mdi-share-variant</v-icon>
                    <span class="d-none d-sm-inline">Share</span>
                  </v-btn>

                  <!-- Add Anime Button -->
                  <v-btn color="secondary" variant="tonal" size="small" @click="openAddAnimeDialog(favoritesList)">
                    <v-icon start>mdi-plus</v-icon>
                    <span class="d-none d-sm-inline">Add Anime</span>
                  </v-btn>
                </div>
              </div>

              <!-- Loading State -->
              <v-row v-if="favoritesList && loadingListItems[favoritesList.id]">
                <v-col cols="12" class="text-center py-12">
                  <v-progress-circular indeterminate color="primary" size="64" />
                  <p class="text-h6 mt-4">Loading your favorites...</p>
                </v-col>
              </v-row>

              <!-- Results Grid -->
              <div v-if="favoritesList && snapshotFor(favoritesList.id).length > 0">
                <AnimeCardGrid
                  v-if="displayItemsFor(favoritesList.id).length > 0"
                  :items="displayItemsFor(favoritesList.id)"
                  :card-col-size="cardColSize"
                  :select-mode="selectMode"
                  :selected-ids="selectionFor(favoritesList.id)"
                  @toggle-select="(id: number) => toggleSelection(favoritesList!.id, id)"
                />
                <v-row v-else>
                  <v-col cols="12" class="text-center py-12">
                    <v-icon size="64" color="grey">mdi-filter-remove-outline</v-icon>
                    <p class="text-h6 mt-4">No favorites match these filters</p>
                  </v-col>
                </v-row>
              </div>

              <!-- Empty State -->
              <v-row v-else-if="favoritesList && !loadingListItems[favoritesList.id]">
                <v-col cols="12" class="text-center py-12">
                  <v-icon size="80" color="grey">mdi-heart-outline</v-icon>
                  <h2 class="text-h4 mt-4">No favorites yet</h2>
                  <p class="text-h6 text-medium-emphasis mt-2">Start favoriting anime to build your collection</p>
                  <v-btn color="primary" size="large" class="mt-4" to="/welcome">
                    <v-icon start>mdi-heart-plus</v-icon>
                    Start Favoriting
                  </v-btn>
                </v-col>
              </v-row>
            </v-window-item>

            <!-- Custom List Tabs -->
            <v-window-item v-for="list in customLists" :key="list.id" :value="`list-${list.id}`">
              <div class="mb-4 d-flex flex-column flex-sm-row align-start align-sm-center justify-space-between ga-2">
                <div>
                  <h2 class="text-h6 text-sm-h5">{{ list.name }}</h2>
                  <p v-if="list.description" class="text-body-2 text-sm-body-1 text-medium-emphasis">
                    {{ list.description }}
                  </p>
                </div>
                <div class="d-flex ga-1 flex-wrap">
                  <!-- Taste Profile Button -->
                  <v-btn
                    variant="tonal"
                    color="primary"
                    size="small"
                    :loading="loadingTasteProfile && currentAnalysisListId === list.id"
                    @click="viewTasteProfile(list)"
                  >
                    <v-icon start>mdi-chart-box</v-icon>
                    <span class="d-none d-sm-inline">Taste Profile</span>
                  </v-btn>

                  <!-- Recommendations Button -->
                  <v-btn
                    variant="tonal"
                    color="secondary"
                    size="small"
                    :loading="loadingRecommendations && currentAnalysisListId === list.id"
                    @click="viewRecommendations(list)"
                  >
                    <v-icon start>mdi-lightbulb</v-icon>
                    <span class="d-none d-sm-inline">Recommendations</span>
                  </v-btn>

                  <!-- Privacy Toggle -->
                  <v-btn
                    :color="list.isPublic ? 'success' : 'grey'"
                    variant="tonal"
                    size="small"
                    @click="toggleListPrivacy(list)"
                  >
                    <v-icon start>{{ list.isPublic ? 'mdi-earth' : 'mdi-lock' }}</v-icon>
                    <span class="d-none d-sm-inline">{{ list.isPublic ? 'Public' : 'Private' }}</span>
                  </v-btn>

                  <!-- Share Button -->
                  <v-btn
                    v-if="list.isPublic && list.shareToken"
                    variant="tonal"
                    size="small"
                    @click="copyShareLink(list)"
                  >
                    <v-icon start>mdi-share-variant</v-icon>
                    <span class="d-none d-sm-inline">Share</span>
                  </v-btn>

                  <!-- Add Anime Button -->
                  <v-btn color="secondary" variant="tonal" size="small" @click="openAddAnimeDialog(list)">
                    <v-icon start>mdi-plus</v-icon>
                    <span class="d-none d-sm-inline">Add Anime</span>
                  </v-btn>

                  <!-- Edit Button -->
                  <v-btn variant="tonal" size="small" @click="editList(list)">
                    <v-icon>mdi-pencil</v-icon>
                  </v-btn>

                  <!-- Delete Button -->
                  <v-btn color="error" variant="tonal" size="small" @click="confirmDeleteList(list)">
                    <v-icon>mdi-delete</v-icon>
                  </v-btn>
                </div>
              </div>

              <!-- Loading State -->
              <v-row v-if="loadingListItems[list.id]">
                <v-col cols="12" class="text-center py-12">
                  <v-progress-circular indeterminate color="primary" size="64" />
                  <p class="text-h6 mt-4">Loading list items...</p>
                </v-col>
              </v-row>

              <!-- Results Grid -->
              <div v-if="snapshotFor(list.id).length > 0">
                <AnimeCardGrid
                  v-if="displayItemsFor(list.id).length > 0"
                  :items="displayItemsFor(list.id)"
                  :card-col-size="cardColSize"
                  :select-mode="selectMode"
                  :selected-ids="selectionFor(list.id)"
                  @toggle-select="(id: number) => toggleSelection(list.id, id)"
                />
                <v-row v-else>
                  <v-col cols="12" class="text-center py-12">
                    <v-icon size="64" color="grey">mdi-filter-remove-outline</v-icon>
                    <p class="text-h6 mt-4">No items match these filters</p>
                  </v-col>
                </v-row>
              </div>

              <!-- Empty State -->
              <v-row v-else-if="!loadingListItems[list.id]">
                <v-col cols="12" class="text-center py-12">
                  <v-icon size="80" color="grey">mdi-bookmark-outline</v-icon>
                  <h2 class="text-h4 mt-4">No items in this list</h2>
                  <p class="text-h6 text-medium-emphasis mt-2">Start adding anime to this list</p>
                </v-col>
              </v-row>
            </v-window-item>
          </v-window>
        </template>
      </v-container>
    </v-main>

    <!-- Create List Dialog -->
    <v-dialog v-model="showCreateListDialog" max-width="500">
      <v-card>
        <v-card-title>Create New List</v-card-title>
        <v-card-text>
          <v-text-field
            v-model="newListName"
            label="List Name"
            autocomplete="off"
            variant="outlined"
            density="comfortable"
            autofocus
          />
          <v-textarea
            v-model="newListDescription"
            label="Description (optional)"
            autocomplete="off"
            variant="outlined"
            density="comfortable"
            rows="3"
          />
          <v-checkbox v-model="newListIsPublic" label="Make this list public" hide-details />
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showCreateListDialog = false">Cancel</v-btn>
          <v-btn
            color="primary"
            variant="flat"
            :loading="creatingList"
            :disabled="!newListName.trim()"
            @click="createNewList"
          >
            Create
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <!-- Edit List Dialog -->
    <v-dialog v-model="showEditListDialog" max-width="500">
      <v-card v-if="editingList">
        <v-card-title>Edit List</v-card-title>
        <v-card-text>
          <v-text-field
            v-model="editListName"
            label="List Name"
            autocomplete="off"
            variant="outlined"
            density="comfortable"
          />
          <v-textarea
            v-model="editListDescription"
            label="Description (optional)"
            autocomplete="off"
            variant="outlined"
            density="comfortable"
            rows="3"
          />
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showEditListDialog = false">Cancel</v-btn>
          <v-btn
            color="primary"
            variant="flat"
            :loading="savingList"
            :disabled="!editListName.trim()"
            @click="saveListEdits"
          >
            Save
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <!-- Delete Confirmation Dialog -->
    <v-dialog v-model="showDeleteDialog" max-width="400">
      <v-card v-if="deletingList">
        <v-card-title>Delete List?</v-card-title>
        <v-card-text>
          Are you sure you want to delete "{{ deletingList.name }}"? This action cannot be undone.
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showDeleteDialog = false">Cancel</v-btn>
          <v-btn color="error" variant="flat" :loading="deletingListLoading" @click="deleteListConfirmed">
            Delete
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <!-- Make Public Confirmation Dialog -->
    <v-dialog v-model="showMakePublicDialog" max-width="500">
      <v-card v-if="makingPublicList">
        <v-card-title>Make List Public?</v-card-title>
        <v-card-text>
          <p class="mb-3">Are you sure you want to make "{{ makingPublicList.name }}" public?</p>
          <v-alert type="info" variant="tonal" density="compact">
            <div class="text-body-2">
              <strong>Public lists:</strong>
              <ul class="ml-4 mt-1">
                <li>Can be viewed by anyone with the share link</li>
                <li>Will be visible in the public lists discovery page</li>
              </ul>
            </div>
          </v-alert>
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showMakePublicDialog = false">Cancel</v-btn>
          <v-btn color="success" variant="flat" :loading="togglingPrivacy" @click="makePublicConfirmed">
            Make Public
          </v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <!-- Add Anime to List Dialog -->
    <v-dialog v-model="showAddAnimeDialog" max-width="800">
      <v-card v-if="addingToList">
        <v-card-title>Add Anime to "{{ addingToList.name }}"</v-card-title>
        <v-card-text>
          <v-text-field
            v-model="addAnimeSearch"
            placeholder="Search anime..."
            autocomplete="off"
            variant="outlined"
            density="comfortable"
            clearable
            prepend-inner-icon="mdi-magnify"
            autofocus
            class="mb-4"
            @update:model-value="debouncedAddAnimeSearch"
          />

          <!-- Search Results -->
          <div v-if="addAnimeSearchLoading" class="text-center py-4">
            <v-progress-circular indeterminate color="primary" />
          </div>

          <div v-else-if="addAnimeSearchResults.length > 0" style="max-height: 400px; overflow-y: auto">
            <v-row>
              <v-col v-for="anime in addAnimeSearchResults" :key="anime.anilistId" cols="6" sm="4" md="3">
                <v-card
                  class="anime-search-card"
                  hover
                  :class="{ 'already-in-list': isInAddingList(anime.anilistId) }"
                  @click="addAnimeToList(anime)"
                >
                  <v-img
                    :src="anime.coverImage_large || anime.coverImage || '/placeholder-anime.jpg'"
                    aspect-ratio="0.7"
                    cover
                  >
                    <div v-if="isInAddingList(anime.anilistId)" class="already-added-overlay">
                      <v-icon size="48" color="success">mdi-check-circle</v-icon>
                    </div>
                  </v-img>
                  <v-card-title class="text-caption pa-2">
                    {{ anime.title }}
                  </v-card-title>
                </v-card>
              </v-col>
            </v-row>
          </div>

          <div v-else-if="addAnimeSearch" class="text-center py-4 text-medium-emphasis">No anime found</div>

          <div v-else class="text-center py-4 text-medium-emphasis">
            <v-icon size="48" color="grey">mdi-magnify</v-icon>
            <p class="mt-2">Search for anime to add to this list</p>
          </div>
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showAddAnimeDialog = false">Close</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <Snackbar />

    <!-- Taste Profile Dialog -->
    <v-dialog v-model="showTasteProfileDialog" max-width="900">
      <v-card v-if="tasteProfile">
        <v-card-title>
          <v-icon start color="primary">mdi-chart-box</v-icon>
          Taste Profile for "{{ currentAnalysisList?.name }}"
        </v-card-title>
        <v-card-text>
          <TasteProfile :profile-data="tasteProfile" :show-title="false" />
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showTasteProfileDialog = false">Close</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

    <!-- Recommendations Dialog -->
    <v-dialog v-model="showRecommendationsDialog" max-width="1200" scrollable>
      <v-card>
        <v-card-title>
          <v-icon start color="secondary">mdi-lightbulb</v-icon>
          Recommendations Based on "{{ currentAnalysisList?.name }}"
        </v-card-title>
        <v-card-text style="height: 70vh">
          <!-- Same AnimeCard grid as the "For You" recommendations page so the
               popup matches the rest of the app (title, hover description, etc.). -->
          <v-row v-if="recommendations.length > 0">
            <v-col v-for="anime in recommendations" :key="anime.id" cols="6" sm="4" md="3" :lg="cardColSize">
              <AnimeCard :anime="anime" />
            </v-col>
          </v-row>
          <div v-else class="text-center py-12">
            <v-icon size="80" color="grey">mdi-lightbulb-outline</v-icon>
            <h3 class="text-h5 mt-4">No recommendations available</h3>
          </div>
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showRecommendationsDialog = false">Close</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </v-app>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue';
import { useDisplay } from 'vuetify';
import { FORMAT_LABELS_PLURAL } from '~/utils/formatters';
import { useAuth } from '~/composables/useAuth';
import { useLists } from '~/composables/useLists';
import { useSettings } from '~/composables/useSettings';
import { useSnackbar } from '~/composables/useSnackbar';
import { useCardSize } from '~/composables/useCardSize';
import { usePersonalization } from '~/composables/usePersonalization';
import { useRerank } from '~/composables/useRerank';
import { useAnimeFilters } from '~/composables/useAnimeFilters';
import { subscribeJobEvents, type JobEvent } from '~/composables/useJobStream';
import { getUserListRecommendations, getUserListTasteProfile, searchAnime } from '~/utils/api';
import { matchesAnimeFilters, sortAnimeSummaries } from '~/utils/clientAnimeFilters';
import type { AnimeSummary } from '~/types/entities';
import type { TasteProfileData } from '~/types/api';

interface ManagedList {
  id: number;
  name: string;
  description?: string;
  isPublic: boolean;
  shareToken?: string;
  listType?: string;
  items?: number[];
}

const { isAuthenticated, loading: authLoading } = useAuth();
const {
  userLists,
  fetchLists,
  fetchListItems,
  fetchFavoriteItems,
  listItems,
  listItemsLoading,
  createList,
  updateList,
  deleteList: deleteListApi,
  addToList,
  removeFromList,
} = useLists();
const { includeAdult } = useSettings();

const activeTab = ref('favorites');

// Separate favorites list from custom lists
const favoritesList = computed(() => userLists.value.find(list => list.listType === 'favorites'));

const customLists = computed(() => userLists.value.filter(list => list.listType !== 'favorites'));

// loadingListItems: convenient alias for the template
const loadingListItems = listItemsLoading;

// ── Display snapshot ──
// The grid renders from a per-list snapshot captured when items first load, NOT
// straight from the shared `listItems` cache. This is deliberate: toggling the
// heart on a card calls removeFromList, which mutates the cache — but we don't
// want an accidental unfavorite to make the card vanish mid-session. The card
// stays "waiting" (heart shows empty) and only disappears on reload or an
// explicit refresh (mass-remove, add, includeAdult change).
const displayItems = ref<Record<number, AnimeSummary[]>>({});

const syncDisplay = (listId: number, force = false) => {
  const items = listItems.value[listId];
  if (!items) return;
  if (force || !displayItems.value[listId]) {
    displayItems.value[listId] = [...items];
  }
};

// Populate a snapshot for any list whose items have loaded but isn't snapshotted yet.
watch(
  listItems,
  () => {
    for (const idStr of Object.keys(listItems.value)) {
      syncDisplay(Number(idStr));
    }
  },
  { deep: true, immediate: true },
);

// Raw (pre-filter) snapshot used for "has items" / empty-state checks.
const snapshotFor = (listId?: number): AnimeSummary[] => {
  if (listId === undefined) return [];
  return displayItems.value[listId] ?? listItems.value[listId] ?? [];
};

// ── Card size + shared filter state (same dimensions as home/top-rated) ──
const { mobile } = useDisplay();
const { cardSize, cardColSize } = useCardSize('small');

// Filter dimensions live in the shared composable so the semantics match the
// server-query pages. Favorites apply them CLIENT-SIDE over the snapshot (see
// clientAnimeFilters) since the list is a fixed, already-loaded set.
const {
  selectedEra,
  customYearMin,
  customYearMax,
  selectedGenres,
  selectedTags,
  excludedGenres,
  excludedTags,
  selectedSeason,
  scoreRange,
  episodesMin,
  episodesMax,
  currentSort,
  sortOrder,
  currentFormat,
  hasActiveFilters,
  clearAll,
} = useAnimeFilters();

const sortOptions = [
  { title: 'Random', value: 'random' },
  { title: 'Score', value: 'score' },
  { title: 'Year', value: 'year' },
  { title: 'Title', value: 'title' },
];
// Favorites is auth-gated, so the personalized "For You" sort is always offered.
const displaySortOptions = computed(() => [{ title: 'For You', value: 'for-you' }, ...sortOptions]);
const toggleSortOrder = () => {
  sortOrder.value = sortOrder.value === 'desc' ? 'asc' : 'desc';
};

const eraOptions = [
  { title: 'Pre-1960s', value: 'pre-1960' },
  { title: '1960s-1980s', value: '1960s-1980s' },
  { title: '1990s-2000s', value: '1990s-2000s' },
  { title: '2010s', value: '2010s' },
  { title: '2020s', value: '2020s' },
  { title: 'Custom Range', value: 'custom' },
];
const seasonOptions = [
  { title: 'Winter', value: 'WINTER' },
  { title: 'Spring', value: 'SPRING' },
  { title: 'Summer', value: 'SUMMER' },
  { title: 'Fall', value: 'FALL' },
];

const activeListId = computed(() => {
  if (activeTab.value === 'favorites') return favoritesList.value?.id;
  if (activeTab.value.startsWith('list-')) return parseInt(activeTab.value.replace('list-', ''));
  return undefined;
});

const activeItems = computed(() => snapshotFor(activeListId.value));

// Filter option lists derived from the active list's items (only offer what's there).
const availableFormats = computed(() => {
  const counts: Record<string, number> = {};
  activeItems.value.forEach(a => {
    if (a.format) counts[a.format] = (counts[a.format] || 0) + 1;
  });
  return Object.entries(counts)
    .sort((a, b) => b[1] - a[1])
    .map(([value]) => ({ value, title: FORMAT_LABELS_PLURAL[value] || value }));
});
const availableGenres = computed(() => {
  const set = new Set<string>();
  activeItems.value.forEach(a => (a.genres || []).forEach(g => set.add(g)));
  return [...set].sort();
});
const availableTags = computed(() => {
  const set = new Set<string>();
  activeItems.value.forEach(a => (a.tagNames || []).forEach(t => set.add(t)));
  return [...set].sort();
});

// 'all types' sentinel for the inline format dropdown (empty string = no filter).
const selectedFormat = computed({
  get: () => currentFormat.value ?? '',
  set: value => {
    currentFormat.value = value || null;
  },
});

// Inline include lists drop anything currently excluded (include/exclude are mutually exclusive).
const includeGenreItems = computed(() => availableGenres.value.filter(g => !excludedGenres.value.includes(g)));
const includeTagItems = computed(() => availableTags.value.filter(t => !excludedTags.value.includes(t)));

// ── Active-filter chips / summary (mirrors top-rated) ──
const scoreChanged = computed(() => scoreRange.value[0] !== 0 || scoreRange.value[1] !== 100);
const panelFilterCount = computed(() => {
  let n = 0;
  if (excludedGenres.value.length > 0) n++;
  if (excludedTags.value.length > 0) n++;
  if (selectedSeason.value) n++;
  if (scoreChanged.value) n++;
  if (episodesMin.value || episodesMax.value) n++;
  return n;
});
const eraLabel = (value: string) => eraOptions.find(o => o.value === value)?.title || value;
const seasonLabel = (value: string) => seasonOptions.find(o => o.value === value)?.title || value;
const activeFilterSummary = computed(() => {
  let n = panelFilterCount.value;
  if (selectedEra.value) n++;
  if (selectedGenres.value.length > 0) n++;
  if (selectedTags.value.length > 0) n++;
  return n === 1 ? '1 filter active' : `${n} filters active`;
});

const filtersOpen = ref(false);

const clearAllFilters = () => clearAll();
const removeGenre = (g: string) => {
  selectedGenres.value = selectedGenres.value.filter(x => x !== g);
};
const removeTag = (t: string) => {
  selectedTags.value = selectedTags.value.filter(x => x !== t);
};
const removeExcludeGenre = (g: string) => {
  excludedGenres.value = excludedGenres.value.filter(x => x !== g);
};
const removeExcludeTag = (t: string) => {
  excludedTags.value = excludedTags.value.filter(x => x !== t);
};
const removeFilter = (dim: 'era' | 'season' | 'score' | 'episodes') => {
  if (dim === 'era') selectedEra.value = null;
  else if (dim === 'season') selectedSeason.value = null;
  else if (dim === 'score') scoreRange.value = [0, 100];
  else if (dim === 'episodes') {
    episodesMin.value = null;
    episodesMax.value = null;
  }
};

// ── Dynamic sort orders: personalized "For You" and a stable per-session shuffle ──
const { fetchRerankOrder } = useRerank();
const { fetchEligibility } = usePersonalization();
const rerankOrder = ref<Map<number, number> | null>(null);
const randomOrder = ref<Map<number, number> | null>(null);

const loadRerankOrder = async () => {
  const ids = activeItems.value.map(a => Number(a.anilistId)).filter(id => Number.isFinite(id) && id > 0);
  if (ids.length === 0) return;
  rerankOrder.value = await fetchRerankOrder([...new Set(ids)]);
  if (!rerankOrder.value && currentSort.value === 'for-you') currentSort.value = 'random';
};
const buildRandomOrder = () => {
  const m = new Map<number, number>();
  activeItems.value.forEach(a => m.set(Number(a.anilistId), Math.random()));
  randomOrder.value = m;
};
const refreshDynamicOrder = () => {
  if (currentSort.value === 'for-you') loadRerankOrder();
  else if (currentSort.value === 'random') buildRandomOrder();
};

// Default to "For You" for eligible users (overridable via the sort control).
// Eligibility is session-cached (usePersonalization) — no round trip on repeat mounts.
onMounted(async () => {
  try {
    if (await fetchEligibility()) currentSort.value = 'for-you';
    else refreshDynamicOrder();
  } catch {
    refreshDynamicOrder();
  }
});

// Recompute the active sort's order when the sort or the active tab changes, and
// when a tab's items finish loading. Orders are scoped to the active tab's set.
watch([currentSort, activeTab], () => {
  rerankOrder.value = null;
  randomOrder.value = null;
  refreshDynamicOrder();
});
watch(
  () => activeItems.value.length,
  len => {
    if (len === 0) return;
    if (currentSort.value === 'for-you' && !rerankOrder.value) loadRerankOrder();
    else if (currentSort.value === 'random' && !randomOrder.value) buildRandomOrder();
  },
);

const filterCriteria = computed(() => ({
  format: currentFormat.value,
  era: selectedEra.value,
  yearMin: customYearMin.value,
  yearMax: customYearMax.value,
  genres: selectedGenres.value,
  tags: selectedTags.value,
  excludeGenres: excludedGenres.value,
  excludeTags: excludedTags.value,
  season: selectedSeason.value,
  scoreRange: scoreRange.value,
  episodesMin: episodesMin.value,
  episodesMax: episodesMax.value,
}));

const displayItemsFor = (listId?: number): AnimeSummary[] => {
  if (listId === undefined) return [];
  const filtered = snapshotFor(listId).filter(a => matchesAnimeFilters(a, filterCriteria.value));
  return sortAnimeSummaries(filtered, currentSort.value, sortOrder.value, {
    rerankOrder: rerankOrder.value,
    randomOrder: randomOrder.value,
  });
};

// ── Selection ("Select" mode for bulk removal) ──
const emptySelection = new Set<number>();
const selectMode = ref(false);
const selectedByList = ref<Record<number, Set<number>>>({});
const removingItems = ref(false);

const selectionFor = (listId?: number): Set<number> =>
  listId !== undefined ? (selectedByList.value[listId] ?? emptySelection) : emptySelection;

const selectCount = computed(() => selectionFor(activeListId.value).size);

const toggleSelection = (listId: number, animeId: number) => {
  const next = new Set(selectedByList.value[listId] ?? []);
  if (next.has(animeId)) next.delete(animeId);
  else next.add(animeId);
  selectedByList.value = { ...selectedByList.value, [listId]: next };
};

const toggleSelectMode = () => {
  selectMode.value = !selectMode.value;
  if (!selectMode.value) selectedByList.value = {};
};

const removeSelectedActive = async () => {
  const listId = activeListId.value;
  if (listId === undefined) return;
  const selected = selectedByList.value[listId];
  if (!selected || selected.size === 0) return;

  removingItems.value = true;
  const toRemove = Array.from(selected);
  const isFavorites = listId === favoritesList.value?.id;
  try {
    await Promise.all(toRemove.map(animeId => removeFromList(listId, animeId)));
    // Force-refresh from the server, then re-snapshot: this drops both the
    // explicitly selected items and any heart-unfavorited cards still "waiting".
    if (isFavorites) await fetchFavoriteItems(true);
    else await fetchListItems(listId, true);
    syncDisplay(listId, true);
    selectedByList.value = { ...selectedByList.value, [listId]: new Set() };
  } catch (error) {
    console.error('Error removing items:', error);
    snackbar.showError('Failed to remove some items');
  } finally {
    removingItems.value = false;
  }
};

// Create list state
const showCreateListDialog = ref(false);
const newListName = ref('');
const newListDescription = ref('');
const newListIsPublic = ref(false);
const creatingList = ref(false);

// Edit list state
const showEditListDialog = ref(false);
const editingList = ref<ManagedList | null>(null);
const editListName = ref('');
const editListDescription = ref('');
const savingList = ref(false);

// Delete list state
const showDeleteDialog = ref(false);
const deletingList = ref<ManagedList | null>(null);
const deletingListLoading = ref(false);

// Make public state
const showMakePublicDialog = ref(false);
const makingPublicList = ref<ManagedList | null>(null);
const togglingPrivacy = ref(false);

// Add anime to list state
const showAddAnimeDialog = ref(false);
const addingToList = ref<ManagedList | null>(null);
const addAnimeSearch = ref('');
const addAnimeSearchResults = ref<AnimeSummary[]>([]);
const addAnimeSearchLoading = ref(false);

const snackbar = useSnackbar();

// Taste profile and recommendations state
const showTasteProfileDialog = ref(false);
const showRecommendationsDialog = ref(false);
const loadingTasteProfile = ref(false);
const loadingRecommendations = ref(false);
const tasteProfile = ref<TasteProfileData | null>(null);
const recommendations = ref<AnimeSummary[]>([]);
const currentAnalysisList = ref<ManagedList | null>(null);
const currentAnalysisListId = ref<number | null>(null);
const tasteProfileRequestToken = ref(0);
const recommendationsRequestToken = ref(0);
let tasteProfileAbort: AbortController | null = null;
let recommendationsAbort: AbortController | null = null;

const listScopeKey = (list: ManagedList) => (list.listType === 'favorites' ? '' : `list:${list.id}`);

// Subscription primitive for awaiting a background refresh job. Subscribe FIRST,
// then issue the GET, so any terminal event that fires between subscription and
// GET is buffered and replayed by `wait()`. Without this, a job that completes
// in the gap between request and SSE-subscribe would leave the wait hanging.
type JobTerminal = { status: 'ready' | 'failed' | 'aborted'; error?: string };

const startWaitingForJob = (jobType: string, scopeKey: string) => {
  let resolved = false;
  let buffered: JobTerminal | null = null;
  let pendingResolve: ((v: JobTerminal) => void) | null = null;

  const unsubscribe = subscribeJobEvents((ev: JobEvent) => {
    if (resolved) return;
    if (ev.jobType !== jobType) return;
    if ((ev.scopeKey || '') !== scopeKey) return;
    if (ev.status !== 'ready' && ev.status !== 'failed') return;

    const result: JobTerminal = { status: ev.status, error: ev.error };
    if (pendingResolve) {
      resolved = true;
      unsubscribe();
      pendingResolve(result);
    } else {
      buffered = result;
    }
  });

  return {
    wait(signal: AbortSignal): Promise<JobTerminal> {
      if (buffered) {
        resolved = true;
        unsubscribe();
        return Promise.resolve(buffered);
      }
      if (signal.aborted) {
        resolved = true;
        unsubscribe();
        return Promise.resolve({ status: 'aborted' });
      }
      return new Promise(resolve => {
        const onAbort = () => {
          if (resolved) return;
          resolved = true;
          unsubscribe();
          signal.removeEventListener('abort', onAbort);
          resolve({ status: 'aborted' });
        };
        signal.addEventListener('abort', onAbort);
        pendingResolve = v => {
          signal.removeEventListener('abort', onAbort);
          resolve(v);
        };
      });
    },
    dispose() {
      if (resolved) return;
      resolved = true;
      unsubscribe();
    },
  };
};

const createNewList = async () => {
  if (!newListName.value.trim()) return;

  creatingList.value = true;
  try {
    const list = await createList(
      newListName.value.trim(),
      newListDescription.value.trim() || undefined,
      newListIsPublic.value,
    );

    newListName.value = '';
    newListDescription.value = '';
    newListIsPublic.value = false;
    showCreateListDialog.value = false;

    // Switch to the new list tab
    activeTab.value = `list-${list.id}`;
  } catch (error: unknown) {
    snackbar.showError(error instanceof Error ? error.message : 'Failed to create list');
  } finally {
    creatingList.value = false;
  }
};

const editList = (list: ManagedList) => {
  editingList.value = list;
  editListName.value = list.name;
  editListDescription.value = list.description || '';
  showEditListDialog.value = true;
};

const saveListEdits = async () => {
  if (!editingList.value || !editListName.value.trim()) return;

  savingList.value = true;
  try {
    await updateList(editingList.value.id, {
      name: editListName.value.trim(),
      description: editListDescription.value.trim() || undefined,
    });

    showEditListDialog.value = false;
    editingList.value = null;
  } catch (error: unknown) {
    snackbar.showError(error instanceof Error ? error.message : 'Failed to update list');
  } finally {
    savingList.value = false;
  }
};

const toggleListPrivacy = (list: ManagedList) => {
  // If making public, show confirmation dialog
  if (!list.isPublic) {
    makingPublicList.value = list;
    showMakePublicDialog.value = true;
  } else {
    // If making private, no confirmation needed
    makePrivate(list);
  }
};

const makePublicConfirmed = async () => {
  if (!makingPublicList.value) return;

  togglingPrivacy.value = true;
  try {
    await updateList(makingPublicList.value.id, {
      isPublic: true,
    });

    showMakePublicDialog.value = false;
    makingPublicList.value = null;
  } catch (error: unknown) {
    snackbar.showError(error instanceof Error ? error.message : 'Failed to make list public');
  } finally {
    togglingPrivacy.value = false;
  }
};

const makePrivate = async (list: ManagedList) => {
  try {
    await updateList(list.id, {
      isPublic: false,
    });
  } catch (error: unknown) {
    snackbar.showError(error instanceof Error ? error.message : 'Failed to make list private');
  }
};

const copyShareLink = (list: ManagedList) => {
  const url = `${window.location.origin}/lists/${list.shareToken}`;
  navigator.clipboard.writeText(url);
  snackbar.showSuccess('Share link copied to clipboard!');
};

const confirmDeleteList = (list: ManagedList) => {
  deletingList.value = list;
  showDeleteDialog.value = true;
};

const deleteListConfirmed = async () => {
  if (!deletingList.value) return;

  deletingListLoading.value = true;
  const success = await deleteListApi(deletingList.value.id);
  deletingListLoading.value = false;

  if (success) {
    showDeleteDialog.value = false;
    deletingList.value = null;

    // Switch back to favorites tab
    activeTab.value = 'favorites';
  }
};

// Add anime to list functions
const openAddAnimeDialog = (list: ManagedList) => {
  addingToList.value = list;
  addAnimeSearch.value = '';
  addAnimeSearchResults.value = [];
  showAddAnimeDialog.value = true;
};

let addAnimeSearchTimeout: ReturnType<typeof setTimeout> | null = null;
let addAnimeSearchRequestToken = 0;
const debouncedAddAnimeSearch = () => {
  if (addAnimeSearchTimeout) clearTimeout(addAnimeSearchTimeout);
  addAnimeSearchTimeout = setTimeout(() => {
    performAddAnimeSearch();
  }, 300);
};

const performAddAnimeSearch = async () => {
  const requestToken = ++addAnimeSearchRequestToken;
  if (!addAnimeSearch.value || addAnimeSearch.value.length < 2) {
    addAnimeSearchResults.value = [];
    addAnimeSearchLoading.value = false;
    return;
  }

  addAnimeSearchLoading.value = true;

  try {
    const response = await searchAnime(addAnimeSearch.value, {
      limit: 24,
      includeAdult: includeAdult.value,
    });

    if (requestToken !== addAnimeSearchRequestToken) {
      return;
    }

    if (response.success && response.data) {
      addAnimeSearchResults.value = response.data;
    }
  } catch (error) {
    if (requestToken !== addAnimeSearchRequestToken) {
      return;
    }
    console.error('Error searching anime:', error);
    addAnimeSearchResults.value = [];
  } finally {
    if (requestToken === addAnimeSearchRequestToken) {
      addAnimeSearchLoading.value = false;
    }
  }
};

const isInAddingList = (animeId: number | string) => {
  if (!addingToList.value) return false;
  return addingToList.value.items?.includes(parseInt(String(animeId))) || false;
};

const addAnimeToList = async (anime: AnimeSummary) => {
  if (!addingToList.value || isInAddingList(anime.anilistId)) return;

  const success = await addToList(addingToList.value.id, anime.anilistId);

  if (success) {
    // Refresh the list items (force bypass cache) and re-snapshot so the newly
    // added anime shows up in the grid this session.
    await fetchListItems(addingToList.value.id, true);
    syncDisplay(addingToList.value.id, true);
  }
};

// Watch active tab to load list items when needed
watch(activeTab, newTab => {
  if (newTab === 'favorites' && favoritesList.value && !listItems.value[favoritesList.value.id]) {
    fetchListItems(favoritesList.value.id);
  } else if (newTab.startsWith('list-')) {
    const listId = parseInt(newTab.replace('list-', ''));
    if (!listItems.value[listId]) {
      fetchListItems(listId);
    }
  }
});

// Watch includeAdult setting changes to refetch lists and items
watch(
  () => includeAdult.value,
  async newValue => {
    if (!isAuthenticated.value) return;

    // Refetch lists to get updated counts with the new includeAdult value
    await fetchLists(true, newValue); // force refetch with explicit includeAdult value

    // Drop snapshots so they re-sync to the newly filtered data on next read.
    displayItems.value = {};

    // Refetch items for the current active tab (force bypass cache — setting changed)
    if (activeTab.value === 'favorites' && favoritesList.value) {
      await fetchListItems(favoritesList.value.id, true);
      syncDisplay(favoritesList.value.id, true);
    } else if (activeTab.value.startsWith('list-')) {
      const listId = parseInt(activeTab.value.replace('list-', ''));
      await fetchListItems(listId, true);
      syncDisplay(listId, true);
    }
  },
);

// Taste profile and recommendations functions
const viewTasteProfile = async (list: ManagedList) => {
  const items = listItems.value[list.id];
  if (!items || items.length === 0) {
    snackbar.showError('This list is empty. Add some anime first!');
    return;
  }

  if (items.length < 3) {
    snackbar.showError(`Need at least 3 anime in this list to build a taste profile (${items.length}/3)`);
    return;
  }

  currentAnalysisList.value = list;
  currentAnalysisListId.value = list.id;
  loadingTasteProfile.value = true;
  tasteProfile.value = null;
  const requestToken = ++tasteProfileRequestToken.value;
  const scopeKey = listScopeKey(list);

  // Supersede any in-flight wait so its SSE subscriber unsubscribes immediately.
  tasteProfileAbort?.abort();
  tasteProfileAbort = new AbortController();
  const abortSignal = tasteProfileAbort.signal;

  const isCancelled = () => requestToken !== tasteProfileRequestToken.value;

  // Subscribe BEFORE the GET so a job that completes between request and
  // subscription is captured (buffered) rather than missed.
  const subscription = startWaitingForJob('taste_profile', scopeKey);

  try {
    let response = await getUserListTasteProfile(list.id);
    if (isCancelled()) return;

    // Show whatever profile we already have (stale or fresh) right away.
    if (response.exists && response.profile) {
      tasteProfile.value = response.profile;
      showTasteProfileDialog.value = true;
      loadingTasteProfile.value = false;
      currentAnalysisListId.value = null;
    }

    if (response.status === 'failed') {
      snackbar.showError(response.message || 'Failed to build the taste profile for this list');
      return;
    }

    // If a refresh job is actively running, wait for it via SSE then refetch.
    // status==='pending' without isRefreshing means no worker is on it — treat as
    // "not built yet" to avoid hanging indefinitely.
    if (response.isRefreshing) {
      const result = await subscription.wait(abortSignal);
      if (isCancelled() || result.status === 'aborted') return;

      if (result.status === 'failed') {
        snackbar.showError(result.error || 'Failed to build the taste profile for this list');
        return;
      }

      response = await getUserListTasteProfile(list.id);
      if (isCancelled()) return;

      if (response.exists && response.profile) {
        tasteProfile.value = response.profile;
        showTasteProfileDialog.value = true;
      } else {
        snackbar.showError(response.message || 'No taste profile available for this list');
      }
      return;
    }

    if (!response.exists || !response.profile) {
      snackbar.showError(response.message || 'No taste profile available for this list');
    }
  } catch (error: unknown) {
    console.error('Error computing taste profile:', error);
    snackbar.showError(error instanceof Error ? error.message : 'Failed to load taste profile');
  } finally {
    subscription.dispose();
    if (!isCancelled()) {
      loadingTasteProfile.value = false;
      currentAnalysisListId.value = null;
    }
  }
};

const viewRecommendations = async (list: ManagedList) => {
  const items = listItems.value[list.id];
  if (!items || items.length === 0) {
    snackbar.showError('This list is empty. Add some anime first!');
    return;
  }
  if (items.length < 3) {
    snackbar.showError(`Need at least 3 anime in this list to compute recommendations (${items.length}/3)`);
    return;
  }

  currentAnalysisList.value = list;
  currentAnalysisListId.value = list.id;
  loadingRecommendations.value = true;
  recommendations.value = [];
  const requestToken = ++recommendationsRequestToken.value;
  const scopeKey = listScopeKey(list);

  recommendationsAbort?.abort();
  recommendationsAbort = new AbortController();
  const abortSignal = recommendationsAbort.signal;

  const isCancelled = () => requestToken !== recommendationsRequestToken.value;

  const subscription = startWaitingForJob('recommendations', scopeKey);

  try {
    let response = await getUserListRecommendations(list.id);
    if (isCancelled()) return;

    // Show whatever data we already have (stale or fresh) right away.
    const hasInitialData = Array.isArray(response.data) && response.data.length > 0;
    if (Array.isArray(response.data)) recommendations.value = response.data;
    if (hasInitialData || response.status === 'ready' || response.status === 'stale') {
      showRecommendationsDialog.value = true;
      loadingRecommendations.value = false;
      currentAnalysisListId.value = null;
    }

    if (response.status === 'failed') {
      snackbar.showError(response.message || 'Failed to build recommendations for this list');
      return;
    }

    if (response.isRefreshing) {
      const result = await subscription.wait(abortSignal);
      if (isCancelled() || result.status === 'aborted') return;

      if (result.status === 'failed') {
        snackbar.showError(result.error || 'Failed to build recommendations for this list');
        return;
      }

      response = await getUserListRecommendations(list.id);
      if (isCancelled()) return;

      if (Array.isArray(response.data)) recommendations.value = response.data;
      if (!showRecommendationsDialog.value) showRecommendationsDialog.value = true;
      return;
    }

    if (!hasInitialData) {
      // Pending with no active worker — surface as empty-state dialog so the user
      // can see "no recommendations available" and try again later.
      showRecommendationsDialog.value = true;
    }
  } catch (error: unknown) {
    console.error('Error getting recommendations:', error);
    snackbar.showError(error instanceof Error ? error.message : 'Failed to load recommendations');
  } finally {
    subscription.dispose();
    if (!isCancelled()) {
      loadingRecommendations.value = false;
      currentAnalysisListId.value = null;
    }
  }
};

// Load lists when authenticated
const loadUserLists = async () => {
  if (!isAuthenticated.value) return;

  await fetchLists();
  // fetchFavoriteItems uses session cache — skips if already loaded
  await fetchFavoriteItems();
};

// Load lists once auth resolves (covers both initial load and login)
watch(
  () => isAuthenticated.value,
  authenticated => {
    if (authenticated) {
      loadUserLists();
    }
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  tasteProfileAbort?.abort();
  recommendationsAbort?.abort();
});
</script>

<style scoped>
/* Desktop Filters dropdown: cap height so long genre/tag lists scroll inside the menu. */
.filter-menu-card {
  max-height: 70vh;
  overflow-y: auto;
}

/* Mobile fullscreen filter dialog: header + scrollable body + pinned action button. */
.mobile-filter-card {
  display: flex;
  flex-direction: column;
  height: 100%;
}

.filter-sheet-body {
  flex: 1 1 auto;
  overflow-y: auto;
}

/* Remove forced uppercase from tabs */
:deep(.v-tab) {
  text-transform: none !important;
}

.anime-search-card {
  transition: all 0.2s ease;
  cursor: pointer;
}

.anime-search-card:hover {
  transform: translateY(-4px);
  box-shadow: 0 4px 12px rgba(0, 0, 0, 0.2);
}

.anime-search-card.already-in-list {
  opacity: 0.6;
  cursor: default;
}

.anime-search-card.already-in-list:hover {
  transform: none;
}

.already-added-overlay {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  bottom: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(var(--color-overlay-rgb), 0.6);
}
</style>
