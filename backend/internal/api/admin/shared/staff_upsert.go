package shared

import (
	"strconv"
	"strings"
)

// StaffUpsertRow is one row destined for the staff table, ready for
// pgx.Batch.Queue against StaffUpsertSQL. Nullable scalars are *int32
// (nil → SQL NULL); array columns are nil when the source had no data
// so the COALESCE in StaffUpsertSQL preserves the existing DB value.
type StaffUpsertRow struct {
	StaffID            int32
	NameEn             string
	NameJa             string
	Language           string
	ImageLarge         string
	ImageMedium        string
	Description        string
	PrimaryOccupations []string
	Gender             string
	DOBYear            *int32
	DOBMonth           *int32
	DOBDay             *int32
	DODYear            *int32
	DODMonth           *int32
	DODDay             *int32
	Age                *int32
	YearsActive        []int32
	HomeTown           string
	BloodType          string
	AlternativeNames   []string
}

// StaffUpsertSQL inserts or merges one row into staff. For every field, a
// blank/empty/null incoming value preserves whatever's already in the
// table — protects against AniList returning a partial record and
// clobbering richer historical data. NULLIF(”, ”) -> NULL, COALESCE
// then falls back to the existing value.
const StaffUpsertSQL = `
	INSERT INTO staff (
		staff_id, name_en, name_ja, language,
		image_large, image_medium, description,
		primary_occupations, gender,
		date_of_birth_year, date_of_birth_month, date_of_birth_day,
		date_of_death_year, date_of_death_month, date_of_death_day,
		age, years_active, home_town, blood_type, alternative_names
	) VALUES (
		$1, $2, $3, $4,
		$5, $6, $7,
		$8, $9,
		$10, $11, $12,
		$13, $14, $15,
		$16, $17, $18, $19, $20
	)
	ON CONFLICT (staff_id) DO UPDATE SET
		name_en             = COALESCE(NULLIF(EXCLUDED.name_en, ''),    staff.name_en),
		name_ja             = COALESCE(NULLIF(EXCLUDED.name_ja, ''),    staff.name_ja),
		language            = COALESCE(NULLIF(EXCLUDED.language, ''),   staff.language),
		image_large         = COALESCE(NULLIF(EXCLUDED.image_large, ''),    staff.image_large),
		image_medium        = COALESCE(NULLIF(EXCLUDED.image_medium, ''),   staff.image_medium),
		description         = COALESCE(NULLIF(EXCLUDED.description, ''),    staff.description),
		primary_occupations = COALESCE(EXCLUDED.primary_occupations, staff.primary_occupations),
		gender              = COALESCE(NULLIF(EXCLUDED.gender, ''),     staff.gender),
		date_of_birth_year  = COALESCE(EXCLUDED.date_of_birth_year,  staff.date_of_birth_year),
		date_of_birth_month = COALESCE(EXCLUDED.date_of_birth_month, staff.date_of_birth_month),
		date_of_birth_day   = COALESCE(EXCLUDED.date_of_birth_day,   staff.date_of_birth_day),
		date_of_death_year  = COALESCE(EXCLUDED.date_of_death_year,  staff.date_of_death_year),
		date_of_death_month = COALESCE(EXCLUDED.date_of_death_month, staff.date_of_death_month),
		date_of_death_day   = COALESCE(EXCLUDED.date_of_death_day,   staff.date_of_death_day),
		age                 = COALESCE(EXCLUDED.age,                 staff.age),
		years_active        = COALESCE(EXCLUDED.years_active,        staff.years_active),
		home_town           = COALESCE(NULLIF(EXCLUDED.home_town, ''),  staff.home_town),
		blood_type          = COALESCE(NULLIF(EXCLUDED.blood_type, ''), staff.blood_type),
		alternative_names   = COALESCE(EXCLUDED.alternative_names,   staff.alternative_names)`

// StaffUpsertArgs flattens a StaffUpsertRow into the positional argument
// slice expected by StaffUpsertSQL. Centralising the order here keeps
// callers honest if columns are ever added.
func StaffUpsertArgs(r StaffUpsertRow) []any {
	return []any{
		r.StaffID, r.NameEn, r.NameJa, r.Language,
		r.ImageLarge, r.ImageMedium, r.Description,
		r.PrimaryOccupations, r.Gender,
		r.DOBYear, r.DOBMonth, r.DOBDay,
		r.DODYear, r.DODMonth, r.DODDay,
		r.Age, r.YearsActive, r.HomeTown, r.BloodType,
		r.AlternativeNames,
	}
}

// ParseStaffCSVRow converts one record from staff_delta.csv into a
// StaffUpsertRow. Empty/missing fields become "" or nil — the COALESCE
// rules in StaffUpsertSQL turn those into "preserve existing" semantics.
func ParseStaffCSVRow(staffID int32, record []string, getField func([]string, string) string) StaffUpsertRow {
	return StaffUpsertRow{
		StaffID:            staffID,
		NameEn:             getField(record, "name_full"),
		NameJa:             getField(record, "name_native"),
		Language:           getField(record, "languageV2"),
		ImageLarge:         getField(record, "image_large"),
		ImageMedium:        getField(record, "image_medium"),
		Description:        getField(record, "description"),
		PrimaryOccupations: ParsePipeStrings(getField(record, "primaryOccupations")),
		Gender:             getField(record, "gender"),
		DOBYear:            ParseNullableInt(getField(record, "dateOfBirth_year")),
		DOBMonth:           ParseNullableInt(getField(record, "dateOfBirth_month")),
		DOBDay:             ParseNullableInt(getField(record, "dateOfBirth_day")),
		DODYear:            ParseNullableInt(getField(record, "dateOfDeath_year")),
		DODMonth:           ParseNullableInt(getField(record, "dateOfDeath_month")),
		DODDay:             ParseNullableInt(getField(record, "dateOfDeath_day")),
		Age:                ParseNullableInt(getField(record, "age")),
		YearsActive:        ParsePipeInts(getField(record, "yearsActive")),
		HomeTown:           getField(record, "homeTown"),
		BloodType:          getField(record, "bloodType"),
		AlternativeNames:   ParsePipeStrings(getField(record, "alternativeNames")),
	}
}

// ParsePipeStrings splits "a|b|c" into ["a","b","c"]. Empty input → nil
// (encoded as SQL NULL by pgx) so the COALESCE preserves existing DB rows.
func ParsePipeStrings(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "|")
}

// ParsePipeInts splits "2010|2015|2020" into []int32{2010,2015,2020}.
// Empty / unparseable elements are dropped; empty input → nil.
func ParsePipeInts(s string) []int32 {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "|")
	out := make([]int32, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseInt(p, 10, 32)
		if err != nil {
			continue
		}
		out = append(out, int32(n))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ParseNullableInt returns nil for empty / unparseable strings so pgx
// encodes the parameter as SQL NULL.
func ParseNullableInt(s string) *int32 {
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return nil
	}
	v := int32(n)
	return &v
}
