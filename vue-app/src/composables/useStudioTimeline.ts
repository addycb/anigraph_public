import { ref, computed, watch, type ComputedRef } from 'vue'
import { api } from '~/utils/api'
import { formatSeason, getScoreColor } from '~/utils/formatters'
import { useSettings } from '~/composables/useSettings'
import { filterAdultGenres } from '~/utils/contentFilters'
import type { AnimeSummary } from '~/types/entities'

interface StudioAnime extends AnimeSummary {
  coverImage_large?: string
  coverImage_extraLarge?: string
  season?: string | null
}

interface StudioProduction {
  anime?: StudioAnime | null
  isMain?: boolean
  animeList?: TimelineAnimeSummary[] | null
}

interface StudioStats {
  data?: {
    name?: string
    imageUrl?: string | null
    mainProductions?: StudioProduction[]
  }
  success?: boolean
  name?: string
  imageUrl?: string | null
  mainProductions?: StudioProduction[]
}

interface TimelineAnimeSummary {
  anilistId: string | number
  title: string
  averageScore: number
  seasonYear: number
  season?: string | null
  coverImage?: string
}

interface TimelinePoint {
  x: number
  y: number
  score: number
  averageScore: number
  title: string
  anilistId: string | number | undefined
  coverImage?: string
  format?: string | null
  year?: number | null
  seasonYear?: number | null
  season?: string | null
  label: string
  isCurrentAnime: boolean
  animeList: TimelineAnimeSummary[] | null
  isAggregated: boolean
}

export function useStudioTimeline(anime: ComputedRef<AnimeSummary | null>) {
  const { includeAdult } = useSettings()
  const mainStudioName = computed(() => {
    const studios = anime.value?.studios
    if (!studios || studios.length === 0) return null
    const main = studios.find(s => typeof s === 'object' && !!s?.name)
    return typeof main === 'object' ? main.name : null
  })

  const studioStatsResponse = ref<StudioStats | null>(null)
  const studioStatsLoading = ref(false)

  const fetchStudioStats = async () => {
    if (!mainStudioName.value) {
      studioStatsResponse.value = { success: false }
      return
    }
    studioStatsLoading.value = true
    try {
      studioStatsResponse.value = await api<StudioStats>(`/studio/${encodeURIComponent(mainStudioName.value)}`)
    } catch (e) {
      console.error('Error fetching studio stats:', e)
      studioStatsResponse.value = { success: false }
    } finally {
      studioStatsLoading.value = false
    }
  }

  watch(
    mainStudioName,
    () => {
      fetchStudioStats()
    },
    { immediate: true },
  )

  const studioStats = computed(() => (studioStatsResponse.value?.success ? studioStatsResponse.value.data : null))
  const loadingStudioStats = computed(() => studioStatsLoading.value)

  const studioYearType = ref<'season' | 'year'>('season')
  const studioStatsOpen = ref<number | undefined>(0)
  const selectedStudioGenre = ref<string | null>(null)
  const showCurrentAnimeOnStudioChart = ref(true)

  const selectedYearData = ref<{
    year: number
    season?: string
    label: string
    anime: Array<{
      anilistId: string | number
      title: string
      averageScore: number
      seasonYear: number
      season?: string | null
      coverImage?: string
    }>
  } | null>(null)

  const hoveredTimelinePoint = ref<{ point: TimelinePoint; x: number; y: number } | null>(null)

  const studioComparativeStats = computed(() => {
    if (!studioStats.value || !anime.value) return null

    const allProductions = studioStats.value.mainProductions || []
    if (allProductions.length === 0) return null

    const currentAnimeScore = anime.value.averageScore
    const currentAnimeYear = anime.value.seasonYear
    const currentAnimeFormat = anime.value.format
    const currentAnimeGenres = filterAdultGenres(anime.value.genres, includeAdult.value)

    const productionsWithScores = allProductions.filter(p => p.anime?.averageScore)

    const currentAnimeInList = productionsWithScores.find(p => p.anime?.anilistId === anime.value!.anilistId)

    const sortedByScore = [...productionsWithScores].sort(
      (a, b) => (b.anime?.averageScore || 0) - (a.anime?.averageScore || 0),
    )

    let overallRank = 0
    let totalWithScores = productionsWithScores.length

    if (currentAnimeInList) {
      overallRank = sortedByScore.findIndex(p => p.anime?.anilistId === anime.value!.anilistId) + 1
    } else if (currentAnimeScore) {
      overallRank = sortedByScore.filter(p => (p.anime?.averageScore || 0) > currentAnimeScore).length + 1
      totalWithScores = totalWithScores + 1
    }

    const avgScore =
      productionsWithScores.reduce((sum: number, p) => sum + (p.anime?.averageScore || 0), 0) /
      productionsWithScores.length
    const scoreDiff = currentAnimeScore ? currentAnimeScore - avgScore : 0

    const yearProductions = productionsWithScores.filter(p => p.anime?.seasonYear === currentAnimeYear)
    const yearSorted = [...yearProductions].sort((a, b) => (b.anime?.averageScore || 0) - (a.anime?.averageScore || 0))
    const yearRank = yearSorted.findIndex(p => p.anime?.anilistId === anime.value!.anilistId) + 1
    const yearTotal = yearProductions.length

    const formatProductions = productionsWithScores.filter(p => p.anime?.format === currentAnimeFormat)
    const formatSorted = [...formatProductions].sort(
      (a, b) => (b.anime?.averageScore || 0) - (a.anime?.averageScore || 0),
    )
    const formatRank = formatSorted.findIndex(p => p.anime?.anilistId === anime.value!.anilistId) + 1
    const formatTotal = formatProductions.length

    const genreStats = currentAnimeGenres
      .map((genre: string) => {
        const genreProductions = productionsWithScores.filter(p =>
          filterAdultGenres(p.anime?.genres, includeAdult.value).includes(genre),
        )
        const genreAvg =
          genreProductions.reduce((sum: number, p) => sum + (p.anime?.averageScore || 0), 0) / genreProductions.length
        const genreSorted = [...genreProductions].sort(
          (a, b) => (b.anime?.averageScore || 0) - (a.anime?.averageScore || 0),
        )
        const genreRank = genreSorted.findIndex(p => p.anime?.anilistId === anime.value!.anilistId) + 1
        const genreScoreDiff = currentAnimeScore ? currentAnimeScore - genreAvg : 0

        return {
          genre,
          rank: genreRank,
          total: genreProductions.length,
          diff: genreScoreDiff,
        }
      })
      .filter(stat => stat.total > 1)

    const productionsWithYearAndScore = allProductions.filter(p => p.anime?.seasonYear && p.anime?.averageScore)

    const seasonOrder: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }
    const sortedChronologically = [...productionsWithYearAndScore].sort((a, b) => {
      const yearA = a.anime?.seasonYear || 0
      const yearB = b.anime?.seasonYear || 0
      if (yearA !== yearB) return yearA - yearB
      const seasonA = seasonOrder[a.anime?.season ?? ''] || 0
      const seasonB = seasonOrder[b.anime?.season ?? ''] || 0
      return seasonA - seasonB
    })

    const currentIndex = sortedChronologically.findIndex(p => p.anime?.anilistId === anime.value!.anilistId)

    let timelineProductions: StudioProduction[] = []
    if (currentIndex >= 0) {
      const TARGET_BEFORE = 14
      const productionsBefore = sortedChronologically.slice(0, currentIndex)
      const productionsAfter = sortedChronologically.slice(currentIndex + 1)

      if (productionsBefore.length >= TARGET_BEFORE) {
        timelineProductions = [...productionsBefore.slice(-TARGET_BEFORE), sortedChronologically[currentIndex]]
      } else {
        const needFromAfter = TARGET_BEFORE - productionsBefore.length
        timelineProductions = [
          ...productionsBefore,
          sortedChronologically[currentIndex],
          ...productionsAfter.slice(0, needFromAfter),
        ]
      }
    }

    const percentile = overallRank > 0 ? Math.round((overallRank / totalWithScores) * 100) : 0

    return {
      studioName: studioStats.value.name,
      overallRank,
      totalWithScores,
      percentile,
      avgScore: Math.round(avgScore),
      scoreDiff: Math.round(scoreDiff),
      yearRank,
      yearTotal,
      formatRank,
      formatTotal,
      genreStats,
      timelineProductions,
      currentIndex,
    }
  })

  const filteredTimelineProductions = computed(() => {
    if (!studioComparativeStats.value || !studioStats.value) return []

    if (!selectedStudioGenre.value) {
      return studioComparativeStats.value.timelineProductions
    }

    const allProductions = studioStats.value.mainProductions || []
    const seasonOrder: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }

    return allProductions
      .filter(p => p.anime?.seasonYear && p.anime?.averageScore)
      .filter(production => {
        const genres = filterAdultGenres(production.anime?.genres, includeAdult.value)
        return !!selectedStudioGenre.value && genres.includes(selectedStudioGenre.value)
      })
      .sort((a, b) => {
        const yearA = a.anime?.seasonYear || 0
        const yearB = b.anime?.seasonYear || 0
        if (yearA !== yearB) return yearA - yearB
        const seasonA = seasonOrder[a.anime?.season ?? ''] || 0
        const seasonB = seasonOrder[b.anime?.season ?? ''] || 0
        return seasonA - seasonB
      })
  })

  const timelineChartPoints = computed(() => {
    const timeline = filteredTimelineProductions.value
    if (timeline.length === 0) return []

    const chartWidth = 520
    const chartHeight = 180
    const padding = 60
    const bottomPadding = 30

    let dataToPlot = timeline
    if (studioYearType.value === 'year') {
      const yearMap = new Map<number, { year: number; scores: number[]; productions: StudioProduction[] }>()
      let currentAnimeProduction: StudioProduction | null = null

      timeline.forEach(production => {
        const year = production.anime?.seasonYear
        const score = production.anime?.averageScore
        if (!year || !score) return

        if (production.anime?.anilistId === anime.value?.anilistId) {
          currentAnimeProduction = production
          return
        }

        if (!yearMap.has(year)) {
          yearMap.set(year, { year, scores: [], productions: [] })
        }
        const yearData = yearMap.get(year)!
        yearData.scores.push(score)
        yearData.productions.push(production)
      })

      const seasonOrder: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }
      const aggregatedData: StudioProduction[] = Array.from(yearMap.values())
        .filter(yd => yd.productions.length > 0)
        .map((yd): StudioProduction => {
          const baseAnime = yd.productions[0].anime as StudioAnime
          return {
            anime: {
              ...baseAnime,
              averageScore: yd.scores.reduce((a, b) => a + b, 0) / yd.scores.length,
              seasonYear: yd.year,
              season: null,
              title: `${yd.productions.length} production${yd.productions.length > 1 ? 's' : ''}`,
              anilistId: baseAnime.anilistId,
            },
            isMain: true,
            animeList: yd.productions
              .map((p: StudioProduction) => ({
                anilistId: p.anime?.anilistId ?? '',
                title: p.anime?.title || p.anime?.title_english || p.anime?.title_romaji || 'Unknown',
                averageScore: p.anime?.averageScore || 0,
                seasonYear: p.anime?.seasonYear || yd.year,
                season: p.anime?.season ?? null,
                coverImage:
                  p.anime?.coverImage_large || p.anime?.coverImage_extraLarge || p.anime?.coverImage || undefined,
              }))
              .sort((a, b) => {
                return (seasonOrder[a.season ?? ''] || 0) - (seasonOrder[b.season ?? ''] || 0)
              }),
          }
        })

      dataToPlot = currentAnimeProduction
        ? [...aggregatedData, currentAnimeProduction].sort(
            (a, b) => (a.anime?.seasonYear || 0) - (b.anime?.seasonYear || 0),
          )
        : aggregatedData
    }

    const currentAnimeInPlot = dataToPlot.find(p => p.anime?.anilistId === anime.value?.anilistId)
    const otherProductions = dataToPlot.filter(p => p.anime?.anilistId !== anime.value?.anilistId)

    const points: TimelinePoint[] = otherProductions.map((production, index: number) => {
      const score = production.anime?.averageScore || 0
      const x = padding + (index / (otherProductions.length - 1 || 1)) * chartWidth
      const y = bottomPadding + chartHeight - (score / 100) * chartHeight

      const season = production.anime?.season
      const year = production.anime?.seasonYear
      const label =
        studioYearType.value === 'season' && season && year ? `${formatSeason(season)} ${year}` : year ? `${year}` : ''

      return {
        x,
        y,
        score,
        averageScore: score,
        title: production.anime?.title || 'Unknown',
        anilistId: production.anime?.anilistId,
        coverImage:
          production.anime?.coverImage_large ||
          production.anime?.coverImage_extraLarge ||
          production.anime?.coverImage ||
          undefined,
        format: production.anime?.format || null,
        year,
        seasonYear: year,
        season: studioYearType.value === 'season' ? season : null,
        label,
        isCurrentAnime: false,
        animeList: production.animeList || null,
        isAggregated: !!(production.animeList && production.animeList.length > 1),
      }
    })

    if (currentAnimeInPlot && showCurrentAnimeOnStudioChart.value) {
      const currentYear = currentAnimeInPlot.anime?.seasonYear
      const currentSeason = currentAnimeInPlot.anime?.season
      const currentKey =
        studioYearType.value === 'season' && currentSeason ? `${currentSeason}-${currentYear}` : `${currentYear}`

      let currentX = padding
      let foundMatch = false
      for (let i = 0; i < otherProductions.length; i++) {
        const prod = otherProductions[i]
        const prodYear = prod.anime?.seasonYear
        const prodSeason = prod.anime?.season
        const prodKey = studioYearType.value === 'season' && prodSeason ? `${prodSeason}-${prodYear}` : `${prodYear}`

        if (prodKey === currentKey) {
          currentX = points[i].x
          foundMatch = true
          break
        }
      }

      if (!foundMatch && otherProductions.length > 0) {
        const seasonOrder: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }
        const currentValue =
          studioYearType.value === 'season' && currentSeason && currentYear
            ? currentYear * 10 + (seasonOrder[currentSeason] || 0)
            : (currentYear || 0) * 10

        let insertIndex = 0
        for (let i = 0; i < otherProductions.length; i++) {
          const prod = otherProductions[i]
          const prodYear = prod.anime?.seasonYear || 0
          const prodSeason = prod.anime?.season
          const prodValue =
            studioYearType.value === 'season' && prodSeason
              ? prodYear * 10 + (seasonOrder[prodSeason] || 0)
              : prodYear * 10

          if (prodValue < currentValue) {
            insertIndex = i + 1
          } else {
            break
          }
        }

        if (insertIndex === 0) {
          currentX = padding
        } else if (insertIndex >= otherProductions.length) {
          currentX = padding + chartWidth
        } else {
          currentX = (points[insertIndex - 1].x + points[insertIndex].x) / 2
        }
      }

      const score = currentAnimeInPlot.anime?.averageScore || 0
      const y = bottomPadding + chartHeight - (score / 100) * chartHeight
      const label =
        studioYearType.value === 'season' && currentSeason && currentYear
          ? `${formatSeason(currentSeason)} ${currentYear}`
          : currentYear
            ? `${currentYear}`
            : ''

      points.push({
        x: currentX,
        y,
        score,
        averageScore: score,
        title: currentAnimeInPlot.anime?.title || 'Unknown',
        anilistId: currentAnimeInPlot.anime?.anilistId,
        coverImage:
          currentAnimeInPlot.anime?.coverImage_large ||
          currentAnimeInPlot.anime?.coverImage_extraLarge ||
          currentAnimeInPlot.anime?.coverImage ||
          undefined,
        format: currentAnimeInPlot.anime?.format || null,
        year: currentYear,
        seasonYear: currentYear,
        season: studioYearType.value === 'season' ? currentSeason : null,
        label,
        isCurrentAnime: true,
        animeList: currentAnimeInPlot.animeList || null,
        isAggregated: !!(currentAnimeInPlot.animeList && currentAnimeInPlot.animeList.length > 1),
      })
    }

    return points
  })

  const handleYearNodeClick = (point: TimelinePoint) => {
    if (studioYearType.value !== 'year') return
    if (point.isCurrentAnime) return
    if (!point.animeList || point.animeList.length === 0) return

    const seasonOrder: Record<string, number> = { WINTER: 1, SPRING: 2, SUMMER: 3, FALL: 4 }
    const sortedAnime = [...point.animeList].sort((a, b) => {
      return (seasonOrder[a.season ?? ''] || 0) - (seasonOrder[b.season ?? ''] || 0)
    })

    selectedYearData.value = {
      year: point.year || 0,
      season: point.season ?? undefined,
      label: point.label,
      anime: sortedAnime,
    }
  }

  const closeYearOverlay = () => {
    selectedYearData.value = null
  }

  const handleTimelinePointHover = (point: TimelinePoint, event: MouseEvent) => {
    const svgContainer = (event.target as SVGElement).closest('.timeline-chart-container')
    if (!svgContainer) return

    const rect = svgContainer.getBoundingClientRect()
    const x = event.clientX - rect.left + 15
    const y = event.clientY - rect.top - 20

    hoveredTimelinePoint.value = { point, x, y }
  }

  const timelineChartPath = computed(() => {
    const points = timelineChartPoints.value
    const linePoints = points.filter(p => !p.isCurrentAnime)

    if (linePoints.length === 0) return ''
    if (linePoints.length === 1) return `M ${linePoints[0].x},${linePoints[0].y}`

    let path = `M ${linePoints[0].x},${linePoints[0].y}`

    for (let i = 0; i < linePoints.length - 1; i++) {
      const current = linePoints[i]
      const next = linePoints[i + 1]
      const midX = (current.x + next.x) / 2

      path += ` Q ${current.x},${current.y} ${midX},${(current.y + next.y) / 2}`
      path += ` Q ${next.x},${next.y} ${next.x},${next.y}`
    }

    return path
  })

  const shouldShowTimelineYear = (index: number) => {
    const points = timelineChartPoints.value
    const point = points[index]

    if (!point?.year && !point?.label) return false
    if (point.isCurrentAnime) return false
    if (index === 0) return true

    const prevPoint = points[index - 1]
    const currentLabel = point.label || point.year
    const prevLabel = prevPoint?.label || prevPoint?.year
    if (currentLabel === prevLabel) return false

    const MIN_LABEL_SPACING = 70
    let lastShownX = points[0].x

    for (let i = 1; i < index; i++) {
      const p = points[i]
      const pPrev = points[i - 1]
      const pLabel = p.label || p.year
      const pPrevLabel = pPrev?.label || pPrev?.year

      if (p.isCurrentAnime) {
        lastShownX = p.x
      } else if (i > 0 && pLabel !== pPrevLabel) {
        if (p.x - lastShownX >= MIN_LABEL_SPACING) {
          lastShownX = p.x
        }
      }
    }

    return point.x - lastShownX >= MIN_LABEL_SPACING
  }

  const toggleStudioYearType = () => {
    studioYearType.value = studioYearType.value === 'season' ? 'year' : 'season'
  }

  return {
    studioStatsOpen,
    studioYearType,
    selectedStudioGenre,
    showCurrentAnimeOnStudioChart,
    selectedYearData,
    hoveredTimelinePoint,
    studioStats,
    loadingStudioStats,
    studioComparativeStats,
    filteredTimelineProductions,
    timelineChartPoints,
    timelineChartPath,
    handleYearNodeClick,
    closeYearOverlay,
    handleTimelinePointHover,
    getScoreColor,
    shouldShowTimelineYear,
    toggleStudioYearType,
    fetchStudioStats,
  }
}
