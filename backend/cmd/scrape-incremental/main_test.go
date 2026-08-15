package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	anilisterr "anigraph/backend/pkg/anilist"
	"anigraph/backend/pkg/proxy"
)

func TestBuildBatchMediaQueryExactShapes(t *testing.T) {
	got := buildBatchMediaQuery([]int{1, 42}, "ID_DESC")
	want := "{\n" +
		"  p1: Page(page: 1, perPage: 50) {\n" +
		"    pageInfo { hasNextPage lastPage }\n" +
		"    media(sort: ID_DESC) {" + MEDIA_FIELDS + "\n" +
		"    }\n" +
		"  }\n" +
		"  p42: Page(page: 42, perPage: 50) {\n" +
		"    pageInfo { hasNextPage lastPage }\n" +
		"    media(sort: ID_DESC) {" + MEDIA_FIELDS + "\n" +
		"    }\n" +
		"  }\n" +
		"}"
	if got != want {
		t.Fatalf("ID_DESC media batch query mismatch\nwant:\n%s\n\ngot:\n%s", want, got)
	}

	for _, required := range []string{
		"updatedAt",
		"staff(page: 1, perPage: 25)",
		"studios { edges { isMain node { id name } } }",
		"relations {",
	} {
		if !strings.Contains(got, required) {
			t.Fatalf("media batch query missing required field %q", required)
		}
	}
}

func TestBuildBatchMediaQueryUpdatedAtSortExactShape(t *testing.T) {
	got := buildBatchMediaQuery([]int{7}, "UPDATED_AT_DESC")
	want := "{\n" +
		"  p7: Page(page: 7, perPage: 50) {\n" +
		"    pageInfo { hasNextPage lastPage }\n" +
		"    media(sort: UPDATED_AT_DESC) {" + MEDIA_FIELDS + "\n" +
		"    }\n" +
		"  }\n" +
		"}"
	if got != want {
		t.Fatalf("UPDATED_AT_DESC media batch query mismatch\nwant:\n%s\n\ngot:\n%s", want, got)
	}
}

func TestBuildBatchStaffPageQueryExactShape(t *testing.T) {
	tasks := []StaffPageTask{
		{AnimeID: 101, Page: 2},
		{AnimeID: 202, Page: 5},
	}
	got := buildBatchStaffPageQuery(tasks)
	want := "{\n" +
		"  s0: Media(id: 101) { staff(page: 2, perPage: 25) { edges { role node { id } } } }\n" +
		"  s1: Media(id: 202) { staff(page: 5, perPage: 25) { edges { role node { id } } } }\n" +
		"}"
	if got != want {
		t.Fatalf("staff page batch query mismatch\nwant:\n%s\n\ngot:\n%s", want, got)
	}
}

func TestBuildStaffBatchQueryShape(t *testing.T) {
	got := buildStaffBatchQuery([]int{11, 22})
	for _, required := range []string{
		"s0: Staff(id: 11)",
		"s1: Staff(id: 22)",
		"name { full native alternative }",
		"image { large medium }",
		"primaryOccupations",
		"dateOfBirth { year month day }",
		"dateOfDeath { year month day }",
		"yearsActive",
		"bloodType",
	} {
		if !strings.Contains(got, required) {
			t.Fatalf("staff batch query missing %q in:\n%s", required, got)
		}
	}
}

func TestBuildStaffIndividualQueryExactShape(t *testing.T) {
	got := buildStaffIndividualQuery(77)
	want := "{ Staff(id: 77) { id name { full native alternative } languageV2 image { large medium } description primaryOccupations gender dateOfBirth { year month day } dateOfDeath { year month day } age yearsActive homeTown bloodType } }"
	if got != want {
		t.Fatalf("staff individual query mismatch\nwant:\n%s\n\ngot:\n%s", want, got)
	}
}

func TestStaffPageRetryQueryShape(t *testing.T) {
	for _, required := range []string{
		"query ($id: Int, $page: Int, $perPage: Int)",
		"Media(id: $id)",
		"staff(page: $page, perPage: $perPage)",
		"pageInfo { hasNextPage }",
		"edges { role node { id name { full native } } }",
	} {
		if !strings.Contains(STAFF_PAGE_QUERY, required) {
			t.Fatalf("staff retry query missing %q in:\n%s", required, STAFF_PAGE_QUERY)
		}
	}
}

func TestParseBatchMediaResponseShapes(t *testing.T) {
	data := []byte(`{
		"data": {
			"p2": {
				"pageInfo": {"hasNextPage": true},
				"media": [{"id": 2001}, {"id": 2002}]
			},
			"p3": {
				"pageInfo": {"hasNextPage": false},
				"media": []
			},
			"ignored": {"media": [{"id": 9999}]}
		}
	}`)

	got, err := parseBatchMediaResponse(data)
	if err != nil {
		t.Fatalf("parseBatchMediaResponse returned error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 parsed pages, got %d: %#v", len(got), got)
	}
	if !got[2].HasNextPage || len(got[2].Media) != 2 {
		t.Fatalf("page 2 parsed incorrectly: %#v", got[2])
	}
	if got[3].HasNextPage || len(got[3].Media) != 0 {
		t.Fatalf("page 3 parsed incorrectly: %#v", got[3])
	}
}

func TestParseBatchMediaResponseGraphQLErrorsAreAdaptive(t *testing.T) {
	data := []byte(`{
		"errors": [{"message": "Max query complexity should be 500 but got 564.", "status": 400}],
		"data": null
	}`)

	_, err := parseBatchMediaResponse(data)
	if err == nil {
		t.Fatal("expected GraphQL error")
	}
	if !anilisterr.IsAdaptiveBatchError(err) {
		t.Fatalf("expected complexity GraphQL error to be adaptive, got: %v", err)
	}
}

func TestParseBatchStaffPageResponseShapes(t *testing.T) {
	tasks := []StaffPageTask{
		{AnimeID: 101, Page: 2},
		{AnimeID: 202, Page: 3},
		{AnimeID: 303, Page: 4},
	}
	data := []byte(`{
		"data": {
			"s0": {
				"staff": {
					"edges": [
						{"role": "Director", "node": {"id": 1}},
						{"role": "Storyboard", "node": {"id": 2}}
					]
				}
			},
			"s1": null,
			"s2": {
				"staff": {
					"edges": [
						{"role": "Script", "node": {"id": 3}}
					]
				}
			}
		}
	}`)

	got, _, err := parseBatchStaffPageResponse(data, tasks)
	if err != nil {
		t.Fatalf("parseBatchStaffPageResponse returned error: %v", err)
	}
	want := map[int][]StaffEdge{
		0: {{StaffID: 1, Role: "Director"}, {StaffID: 2, Role: "Storyboard"}},
		2: {{StaffID: 3, Role: "Script"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("staff page parse mismatch\nwant: %#v\n got: %#v", want, got)
	}
}

func TestProcessMediaItemsCastsAniListShapeIntoRowsEdgesRelations(t *testing.T) {
	var media []map[string]interface{}
	mustUnmarshal(t, []byte(`[
		{
			"id": 123,
			"title": {"romaji": "Romaji", "english": "English", "native": "Native"},
			"type": "ANIME",
			"format": "TV",
			"status": "FINISHED",
			"description": "Desc",
			"season": "SPRING",
			"seasonYear": 2024,
			"startDate": {"year": 2024, "month": 4, "day": 1},
			"endDate": {"year": 2024, "month": 6, "day": 24},
			"episodes": 12,
			"duration": 24,
			"chapters": 0,
			"volumes": 0,
			"countryOfOrigin": "JP",
			"source": "MANGA",
			"updatedAt": 1710000000,
			"coverImage": {"extraLarge": "xl.jpg", "large": "l.jpg", "medium": "m.jpg", "color": "#abcdef"},
			"bannerImage": "banner.jpg",
			"trailer": {"id": "abc", "site": "youtube", "thumbnail": "thumb.jpg"},
			"genres": ["Action", "Drama"],
			"synonyms": ["Syn 1", "Syn 2"],
			"tags": [{"name": "Found Family", "category": "Theme", "rank": 92}, {"name": "", "rank": 1}],
			"averageScore": 81,
			"meanScore": 79,
			"popularity": 5000,
			"favourites": 321,
			"isLicensed": true,
			"siteUrl": "https://anilist.co/anime/123",
			"rankings": [{"rank": 1, "type": "RATED"}],
			"stats": {"scoreDistribution": [{"score": 80, "amount": 10}]},
			"isAdult": false,
			"studios": {
				"edges": [
					{"isMain": true, "node": {"id": 7, "name": "Main Studio"}},
					{"isMain": false, "node": {"id": 8, "name": "Support Studio"}}
				]
			},
			"staff": {
				"pageInfo": {"hasNextPage": true, "total": 51},
				"edges": [
					{"role": "Director", "node": {"id": 1001, "name": {"full": "Director Name"}}},
					{"role": "Script", "node": {"id": 1002, "name": {"full": "Script Name"}}}
				]
			},
			"relations": {
				"edges": [
					{
						"id": 1,
						"relationType": "SEQUEL",
						"node": {
							"id": 456,
							"type": "ANIME",
							"format": "MOVIE",
							"title": {"romaji": "Related Romaji", "english": "Related English"}
						}
					}
				]
			}
		}
	]`), &media)

	mediaRows := make(chan []string, 1)
	edgeRows := make(chan EdgeRow, 2)
	relationRows := make(chan RelationRow, 1)
	staffPageTasks := make(chan StaffPageTask, 2)
	staffIDsFound := make(chan int, 2)

	stopped := processMediaItems(media, mediaRows, edgeRows, relationRows, staffPageTasks, staffIDsFound, 0)
	if stopped {
		t.Fatal("processMediaItems unexpectedly hit dbMaxID boundary")
	}

	row := <-mediaRows
	assertMediaRowShape(t, row)
	assertRowValues(t, row, map[int]string{
		0:  "123",
		1:  "Romaji",
		2:  "English",
		3:  "Native",
		8:  "SPRING",
		9:  "2024",
		10: "2024",
		11: "4",
		12: "1",
		22: "1710000000",
		31: "Action|Drama",
		32: "Syn 1|Syn 2",
		38: "1",
		42: "0",
		43: "7:Main Studio:1|8:Support Studio:0",
	})
	if !strings.Contains(row[33], `"name":"Found Family"`) || strings.Contains(row[33], `"name":""`) {
		t.Fatalf("tags JSON was not filtered/marshaled as expected: %s", row[33])
	}
	if !strings.Contains(row[40], `"type":"RATED"`) {
		t.Fatalf("rankings JSON not preserved: %s", row[40])
	}
	if !strings.Contains(row[41], `"score":80`) {
		t.Fatalf("score distribution JSON not preserved: %s", row[41])
	}

	edges := []EdgeRow{<-edgeRows, <-edgeRows}
	wantEdges := []EdgeRow{
		{AnimeID: 123, StaffID: 1001, Role: "Director"},
		{AnimeID: 123, StaffID: 1002, Role: "Script"},
	}
	if !reflect.DeepEqual(edges, wantEdges) {
		t.Fatalf("staff edges mismatch\nwant: %#v\n got: %#v", wantEdges, edges)
	}

	staffPages := []StaffPageTask{<-staffPageTasks, <-staffPageTasks}
	wantStaffPages := []StaffPageTask{{AnimeID: 123, Page: 2}, {AnimeID: 123, Page: 3}}
	if !reflect.DeepEqual(staffPages, wantStaffPages) {
		t.Fatalf("extra staff pages mismatch\nwant: %#v\n got: %#v", wantStaffPages, staffPages)
	}

	staffIDs := []int{<-staffIDsFound, <-staffIDsFound}
	if !reflect.DeepEqual(staffIDs, []int{1001, 1002}) {
		t.Fatalf("staff IDs found mismatch: %#v", staffIDs)
	}

	relation := <-relationRows
	wantRelation := RelationRow{
		MediaID:        123,
		RelatedMediaID: 456,
		RelationType:   "SEQUEL",
		RelatedType:    "ANIME",
		RelatedFormat:  "MOVIE",
		RelatedTitle:   "Related Romaji",
	}
	if !reflect.DeepEqual(relation, wantRelation) {
		t.Fatalf("relation mismatch\nwant: %#v\n got: %#v", wantRelation, relation)
	}
}

func TestBuildStaffRowCastsAniListShape(t *testing.T) {
	var staff map[string]interface{}
	mustUnmarshal(t, []byte(`{
		"id": 77,
		"name": {"full": "Full Name", "native": "Native Name", "alternative": ["Alt 1", "Alt 2"]},
		"languageV2": "Japanese",
		"image": {"large": "large.jpg", "medium": "medium.jpg"},
		"description": "Bio",
		"primaryOccupations": ["Director", "Episode Director"],
		"gender": "Male",
		"dateOfBirth": {"year": 1980, "month": 5, "day": 6},
		"dateOfDeath": {"year": null, "month": null, "day": null},
		"age": 44,
		"yearsActive": [2001, 2024],
		"homeTown": "Tokyo",
		"bloodType": "A"
	}`), &staff)

	row := buildStaffRow(staff)
	assertStaffRowShape(t, row)
	assertRowValues(t, row, map[int]string{
		0:  "77",
		1:  "Full Name",
		2:  "Native Name",
		3:  "Japanese",
		4:  "large.jpg",
		5:  "medium.jpg",
		6:  "Bio",
		7:  "Director|Episode Director",
		8:  "Male",
		9:  "1980",
		10: "5",
		11: "6",
		15: "44",
		16: "2001|2024",
		17: "Tokyo",
		18: "A",
		19: "Alt 1|Alt 2",
	})
}

func TestFetchMediaPagesAdaptiveSplitsBatchOnComplexity(t *testing.T) {
	var calls [][]int
	restore := stubAdaptivePost(t, func(payload GraphQLRequest) ([]byte, error) {
		pages := mediaPagesFromQuery(t, payload.Query)
		calls = append(calls, pages)
		if len(pages) > 1 {
			return nil, errors.New("status 400: Max query complexity should be 500 but got 564.")
		}
		return mediaResponseForPages(pages), nil
	})
	defer restore()

	got, failed := fetchMediaPagesAdaptive(nil, []int{1, 2, 3}, "UPDATED_AT_DESC", "test")
	if len(failed) != 0 {
		t.Fatalf("expected no failed pages, got %v", failed)
	}
	if !reflect.DeepEqual(sortedMediaResultPages(got), []int{1, 2, 3}) {
		t.Fatalf("expected pages 1,2,3, got %#v", got)
	}
	wantCalls := [][]int{{1, 2, 3}, {1}, {2, 3}, {2}, {3}}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("unexpected media split calls\nwant: %#v\n got: %#v", wantCalls, calls)
	}
}

func TestFetchMediaPagesAdaptiveReportsSinglePageFailure(t *testing.T) {
	restore := stubAdaptivePost(t, func(payload GraphQLRequest) ([]byte, error) {
		return nil, errors.New("status 400: Max query complexity should be 500 but got 564.")
	})
	defer restore()

	got, failed := fetchMediaPagesAdaptive(nil, []int{9}, "ID_DESC", "test")
	if got != nil {
		t.Fatalf("expected nil results, got %#v", got)
	}
	if !reflect.DeepEqual(failed, []int{9}) {
		t.Fatalf("expected page 9 to fail, got %v", failed)
	}
}

func TestFetchStaffPagesAdaptiveSplitsBatchOnComplexity(t *testing.T) {
	var calls [][]StaffPageTask
	restore := stubAdaptivePost(t, func(payload GraphQLRequest) ([]byte, error) {
		tasks := staffTasksFromQuery(t, payload.Query)
		calls = append(calls, tasks)
		if len(tasks) > 1 {
			return nil, errors.New("status 400: Max query complexity should be 500 but got 600.")
		}
		return staffResponseForTasks(tasks), nil
	})
	defer restore()

	tasks := []StaffPageTask{
		{AnimeID: 101, Page: 2},
		{AnimeID: 202, Page: 3},
		{AnimeID: 303, Page: 4},
	}
	got, failed := fetchStaffPagesAdaptive(nil, tasks, "test")
	if len(failed) != 0 {
		t.Fatalf("expected no failed tasks, got %#v", failed)
	}
	if !reflect.DeepEqual(sortedStaffResultTasks(got), tasks) {
		t.Fatalf("expected all staff tasks to succeed, got %#v", got)
	}
	wantCalls := [][]StaffPageTask{
		tasks,
		{tasks[0]},
		{tasks[1], tasks[2]},
		{tasks[1]},
		{tasks[2]},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("unexpected staff split calls\nwant: %#v\n got: %#v", wantCalls, calls)
	}
}

func TestFetchStaffPagesAdaptiveReportsSingleTaskFailure(t *testing.T) {
	restore := stubAdaptivePost(t, func(payload GraphQLRequest) ([]byte, error) {
		return nil, errors.New("status 400: Max query complexity should be 500 but got 600.")
	})
	defer restore()

	task := StaffPageTask{AnimeID: 404, Page: 6}
	got, failed := fetchStaffPagesAdaptive(nil, []StaffPageTask{task}, "test")
	if got != nil {
		t.Fatalf("expected nil results, got %#v", got)
	}
	if !reflect.DeepEqual(failed, []StaffPageTask{task}) {
		t.Fatalf("expected one failed staff task, got %#v", failed)
	}
}

func stubAdaptivePost(t *testing.T, fn func(GraphQLRequest) ([]byte, error)) func() {
	t.Helper()
	previousPost := graphqlPostForAdaptiveFetch
	previousSleep := adaptiveFetchSleep
	graphqlPostForAdaptiveFetch = func(_ *proxy.Worker, payload GraphQLRequest) ([]byte, error) {
		return fn(payload)
	}
	adaptiveFetchSleep = func(_ time.Duration) {}
	return func() {
		graphqlPostForAdaptiveFetch = previousPost
		adaptiveFetchSleep = previousSleep
	}
}

func mediaPagesFromQuery(t *testing.T, query string) []int {
	t.Helper()
	matches := regexp.MustCompile(`p(\d+): Page\(page: \d+, perPage: 50\)`).FindAllStringSubmatch(query, -1)
	pages := make([]int, 0, len(matches))
	for _, match := range matches {
		var page int
		if _, err := fmt.Sscanf(match[1], "%d", &page); err != nil {
			t.Fatalf("parse media page alias %q: %v", match[1], err)
		}
		pages = append(pages, page)
	}
	return pages
}

func mediaResponseForPages(pages []int) []byte {
	parts := make([]string, 0, len(pages))
	for _, page := range pages {
		parts = append(parts, fmt.Sprintf(`"p%d":{"pageInfo":{"hasNextPage":true},"media":[{"id":%d}]}`, page, page*100))
	}
	return []byte(`{"data":{` + strings.Join(parts, ",") + `}}`)
}

func staffTasksFromQuery(t *testing.T, query string) []StaffPageTask {
	t.Helper()
	re := regexp.MustCompile(`s\d+: Media\(id: (\d+)\) \{ staff\(page: (\d+), perPage: 25\)`)
	matches := re.FindAllStringSubmatch(query, -1)
	tasks := make([]StaffPageTask, 0, len(matches))
	for _, match := range matches {
		var task StaffPageTask
		if _, err := fmt.Sscanf(match[1], "%d", &task.AnimeID); err != nil {
			t.Fatalf("parse anime id %q: %v", match[1], err)
		}
		if _, err := fmt.Sscanf(match[2], "%d", &task.Page); err != nil {
			t.Fatalf("parse staff page %q: %v", match[2], err)
		}
		tasks = append(tasks, task)
	}
	return tasks
}

func staffResponseForTasks(tasks []StaffPageTask) []byte {
	parts := make([]string, 0, len(tasks))
	for i, task := range tasks {
		parts = append(parts, fmt.Sprintf(`"s%d":{"staff":{"edges":[{"role":"Role %d","node":{"id":%d}}]}}`, i, task.Page, task.AnimeID*10+task.Page))
	}
	return []byte(`{"data":{` + strings.Join(parts, ",") + `}}`)
}

func sortedMediaResultPages(results map[int]struct {
	Media       []map[string]interface{}
	HasNextPage bool
}) []int {
	pages := make([]int, 0, len(results))
	for page := range results {
		pages = append(pages, page)
	}
	sort.Ints(pages)
	return pages
}

func sortedStaffResultTasks(results map[StaffPageTask][]StaffEdge) []StaffPageTask {
	tasks := make([]StaffPageTask, 0, len(results))
	for task := range results {
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].AnimeID == tasks[j].AnimeID {
			return tasks[i].Page < tasks[j].Page
		}
		return tasks[i].AnimeID < tasks[j].AnimeID
	})
	return tasks
}

func mustUnmarshal(t *testing.T, data []byte, dst interface{}) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
}

func assertMediaRowShape(t *testing.T, row []string) {
	t.Helper()
	if len(row) != 44 {
		t.Fatalf("media row length = %d, want 44: %#v", len(row), row)
	}
}

func assertStaffRowShape(t *testing.T, row []string) {
	t.Helper()
	if len(row) != 20 {
		t.Fatalf("staff row length = %d, want 20: %#v", len(row), row)
	}
}

func assertRowValues(t *testing.T, row []string, want map[int]string) {
	t.Helper()
	for idx, expected := range want {
		if row[idx] != expected {
			t.Fatalf("row[%d] = %q, want %q\nrow: %#v", idx, row[idx], expected, row)
		}
	}
}
