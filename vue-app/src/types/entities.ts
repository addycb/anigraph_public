export interface NamedItem {
  name: string
}

export interface ExternalLinkItem {
  title?: string | null
  url?: string | null
  site?: string | null
}

export interface RankedTag {
  name: string
  rank?: number | null
  description?: string | null
  category?: string | null
}

export interface FranchiseRef {
  id: number | string
  title?: string | null
  title_english?: string | null
  title_romaji?: string | null
}

export interface AnimeRelation {
  anilistId: number | string
  id?: number | string
  relationType?: string
  title?: string | null
  title_english?: string | null
  title_romaji?: string | null
  format?: string | null
  seasonYear?: number | null
  year?: number | null
  averageScore?: number | null
  coverImage?: string | null
  coverImage_medium?: string | null
  coverImage_large?: string | null
  coverImage_extraLarge?: string | null
  image?: string | null
  description?: string | null
}

export interface AnimeSummary {
  anilistId: number | string
  id?: number | string
  type?: string | null
  title?: string | null
  titleEnglish?: string | null
  titleRomaji?: string | null
  title_english?: string | null
  title_romaji?: string | null
  label?: string | null
  description?: string | null
  coverImage?: string | null
  coverImage_medium?: string | null
  coverImage_large?: string | null
  coverImage_extraLarge?: string | null
  image?: string | null
  bannerImage?: string | null
  format?: string | null
  season?: string | null
  status?: string | null
  isAdult?: boolean | null
  seasonYear?: number | null
  year?: number | null
  averageScore?: number | null
  popularity?: number | null
  episodes?: number | null
  duration?: number | null
  source?: string | null
  countryOfOrigin?: string | null
  malId?: number | string | null
  wikipediaEn?: string | null
  wikipediaJa?: string | null
  wikipediaProductionHtml?: string | null
  wikidataQid?: string | null
  livechartId?: number | string | null
  notifyId?: number | string | null
  tmdbTvId?: number | string | null
  tmdbMovieId?: number | string | null
  tvmazeId?: number | string | null
  tvdbId?: number | string | null
  imdbId?: string | null
  anidbId?: number | string | null
  annId?: number | string | null
  animeplanetSlug?: string | null
  anisearchId?: number | string | null
  annictId?: number | string | null
  kaizeSlug?: string | null
  kitsuId?: number | string | null
  shikimoriId?: number | string | null
  simklId?: number | string | null
  traktId?: number | string | null
  traktType?: string | null
  traktSeason?: number | string | null
  trailer_id?: string | null
  trailer_site?: string | null
  siteUrl?: string | null
  externalLinks?: ExternalLinkItem[]
  studios?: Array<string | NamedItem>
  genres?: string[]
  tags?: RankedTag[]
  tagNames?: string[]
  franchise?: FranchiseRef | null
  sakugabooruTag?: string | null
  sakugabooruClipCount?: number | null
  opCount?: number | null
  axisVector?: Record<string, number | null> | null
}

export interface StaffPerson {
  staff_id: string
  image?: string | null
  image_large?: string | null
  image_medium?: string | null
  name_en?: string | null
  name_ja?: string | null
  primaryOccupations?: string[]
}

export interface StaffCredit {
  staff?: StaffPerson | null
  role?: string | string[] | null
}

export interface CategoryViewAnime extends AnimeSummary {
  isCategoryView?: boolean
  categoryName?: string
  staff?: StaffCredit[]
}

export interface StaffSummary {
  staff_id: string
  gender?: string | null
  dateOfBirth_year?: number | null
  dateOfBirth_month?: number | null
  dateOfBirth_day?: number | null
  dateOfDeath_year?: number | null
  dateOfDeath_month?: number | null
  dateOfDeath_day?: number | null
  age?: number | null
  homeTown?: string | null
  bloodType?: string | null
  primaryOccupations?: string[]
  description?: string | null
  siteUrl?: string | null
  image?: string | null
  image_large?: string | null
  image_medium?: string | null
  name_en?: string | null
  name_ja?: string | null
  pen_name_en?: string | null
  pen_name_ja?: string | null
  sakugabooruTag?: string | null
}
