package graphpayload

import (
	"encoding/json"
	"strconv"
	"strings"
)

type CompactLookups struct {
	NodeTypes  []string `json:"nt,omitempty"`
	NodeGroups []string `json:"ng,omitempty"`
	LinkTypes  []string `json:"lt,omitempty"`
	Categories []string `json:"ct,omitempty"`
	// v2: dictionary of link role values (string or []string), referenced by index.
	Roles []any `json:"rl,omitempty"`
	// v2: image URL directory prefixes; node images are stored as "<idx>:<basename>".
	ImagePrefixes []string `json:"ip,omitempty"`
}

type CompactNode struct {
	ID           string `json:"i"`
	Label        string `json:"l"`
	Type         int    `json:"t"`
	Image        any    `json:"m,omitempty"`
	Group        int    `json:"g"`
	Category     *int   `json:"c,omitempty"`
	Format       any    `json:"f,omitempty"`
	AverageScore any    `json:"a,omitempty"`
	SeasonYear   any    `json:"y,omitempty"`
	Season       any    `json:"s,omitempty"`
	FranchiseID  any    `json:"r,omitempty"`
}

// CompactLink fields hold two encodings: v1 uses string node IDs for
// Source/Target and inline Role values; v2 uses integer node-array indexes
// for Source/Target and an integer index into Lookups.Roles for Role.
type CompactLink struct {
	Source   any  `json:"s"`
	Target   any  `json:"t"`
	Role     any  `json:"r,omitempty"`
	Type     int  `json:"k"`
	Category *int `json:"c,omitempty"`
}

type CompactGraphData struct {
	Version int            `json:"v,omitempty"`
	Nodes   []CompactNode  `json:"n"`
	Links   []CompactLink  `json:"l"`
	Center  string         `json:"c"`
	Lookups CompactLookups `json:"o,omitempty"`
}

type GraphNode struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	Image        any    `json:"image,omitempty"`
	Group        string `json:"group"`
	Category     string `json:"category,omitempty"`
	Format       any    `json:"format,omitempty"`
	AverageScore any    `json:"averageScore,omitempty"`
	SeasonYear   any    `json:"seasonYear,omitempty"`
	Season       any    `json:"season,omitempty"`
	FranchiseID  any    `json:"franchiseId,omitempty"`
}

type GraphLink struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	Role     any    `json:"role,omitempty"`
	Type     string `json:"type"`
	Category string `json:"category,omitempty"`
}

type GraphData struct {
	Nodes  []GraphNode `json:"nodes"`
	Links  []GraphLink `json:"links"`
	Center string      `json:"center"`
}

func CompactLoose(raw map[string]any) CompactGraphData {
	nodeTypes := []string{}
	nodeTypeIndex := map[string]int{}
	nodeGroups := []string{}
	nodeGroupIndex := map[string]int{}
	linkTypes := []string{}
	linkTypeIndex := map[string]int{}
	categories := []string{}
	categoryIndex := map[string]int{}
	roles := []any{}
	roleIndex := map[string]int{}
	imagePrefixes := []string{}
	imagePrefixIndex := map[string]int{}

	indexOf := func(value string, index map[string]int, values *[]string) int {
		if idx, ok := index[value]; ok {
			return idx
		}
		idx := len(*values)
		index[value] = idx
		*values = append(*values, value)
		return idx
	}

	encodeImage := func(value any) any {
		url, ok := value.(string)
		if !ok {
			return value
		}
		slash := strings.LastIndexByte(url, '/')
		if slash < 0 {
			return value
		}
		prefix := url[:slash+1]
		idx, ok := imagePrefixIndex[prefix]
		if !ok {
			idx = len(imagePrefixes)
			imagePrefixIndex[prefix] = idx
			imagePrefixes = append(imagePrefixes, prefix)
		}
		return strconv.Itoa(idx) + ":" + url[slash+1:]
	}

	encodeRole := func(value any) any {
		key, err := json.Marshal(value)
		if err != nil {
			return value
		}
		idx, ok := roleIndex[string(key)]
		if !ok {
			idx = len(roles)
			roleIndex[string(key)] = idx
			roles = append(roles, value)
		}
		return idx
	}

	rawNodes, _ := raw["nodes"].([]map[string]any)
	if rawNodes == nil {
		if genericNodes, ok := raw["nodes"].([]any); ok {
			rawNodes = make([]map[string]any, 0, len(genericNodes))
			for _, node := range genericNodes {
				if m, ok := node.(map[string]any); ok {
					rawNodes = append(rawNodes, m)
				}
			}
		}
	}

	nodes := make([]CompactNode, 0, len(rawNodes))
	nodeIDIndex := make(map[string]int, len(rawNodes))
	for _, node := range rawNodes {
		typeName, _ := node["type"].(string)
		groupName, _ := node["group"].(string)
		compact := CompactNode{
			ID:    stringify(node["id"]),
			Label: stringify(node["label"]),
			Type:  indexOf(typeName, nodeTypeIndex, &nodeTypes),
			Group: indexOf(groupName, nodeGroupIndex, &nodeGroups),
		}
		if value, ok := node["image"]; ok && value != nil {
			compact.Image = encodeImage(value)
		}
		if value, ok := node["format"]; ok && value != nil {
			compact.Format = value
		}
		if value, ok := node["averageScore"]; ok && value != nil {
			compact.AverageScore = value
		}
		if value, ok := node["seasonYear"]; ok && value != nil {
			compact.SeasonYear = value
		}
		if value, ok := node["season"]; ok && value != nil {
			compact.Season = value
		}
		if value, ok := node["franchiseId"]; ok && value != nil {
			compact.FranchiseID = value
		}
		if categoryName, ok := node["category"].(string); ok && categoryName != "" {
			category := indexOf(categoryName, categoryIndex, &categories)
			compact.Category = &category
		}
		nodeIDIndex[compact.ID] = len(nodes)
		nodes = append(nodes, compact)
	}

	rawLinks, _ := raw["links"].([]map[string]any)
	if rawLinks == nil {
		if genericLinks, ok := raw["links"].([]any); ok {
			rawLinks = make([]map[string]any, 0, len(genericLinks))
			for _, link := range genericLinks {
				if m, ok := link.(map[string]any); ok {
					rawLinks = append(rawLinks, m)
				}
			}
		}
	}

	encodeEndpoint := func(value any) any {
		id := stringify(value)
		if idx, ok := nodeIDIndex[id]; ok {
			return idx
		}
		// Dangling link endpoint — keep the string ID so decode round-trips.
		return id
	}

	links := make([]CompactLink, 0, len(rawLinks))
	for _, link := range rawLinks {
		typeName, _ := link["type"].(string)
		compact := CompactLink{
			Source: encodeEndpoint(link["source"]),
			Target: encodeEndpoint(link["target"]),
			Type:   indexOf(typeName, linkTypeIndex, &linkTypes),
		}
		if value, ok := link["role"]; ok && value != nil {
			compact.Role = encodeRole(value)
		}
		if categoryName, ok := link["category"].(string); ok && categoryName != "" {
			category := indexOf(categoryName, categoryIndex, &categories)
			compact.Category = &category
		}
		links = append(links, compact)
	}

	return CompactGraphData{
		Version: 2,
		Nodes:   nodes,
		Links:   links,
		Center:  stringify(raw["center"]),
		Lookups: CompactLookups{
			NodeTypes:     nodeTypes,
			NodeGroups:    nodeGroups,
			LinkTypes:     linkTypes,
			Categories:    categories,
			Roles:         roles,
			ImagePrefixes: imagePrefixes,
		},
	}
}

func Decode(data []byte) (GraphData, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return GraphData{}, err
	}

	if raw, ok := root["nodes"]; ok && raw != nil {
		var decoded GraphData
		if err := json.Unmarshal(data, &decoded); err != nil {
			return GraphData{}, err
		}
		return decoded, nil
	}

	var compact CompactGraphData
	if err := json.Unmarshal(data, &compact); err != nil {
		return GraphData{}, err
	}

	decoded := GraphData{
		Nodes:  make([]GraphNode, 0, len(compact.Nodes)),
		Links:  make([]GraphLink, 0, len(compact.Links)),
		Center: compact.Center,
	}

	for _, node := range compact.Nodes {
		decodedNode := GraphNode{
			ID:           node.ID,
			Label:        node.Label,
			Type:         lookup(compact.Lookups.NodeTypes, node.Type),
			Group:        lookup(compact.Lookups.NodeGroups, node.Group),
			Image:        decodeImage(node.Image, compact.Lookups.ImagePrefixes),
			Format:       node.Format,
			AverageScore: node.AverageScore,
			SeasonYear:   node.SeasonYear,
			Season:       node.Season,
			FranchiseID:  node.FranchiseID,
		}
		if node.Category != nil {
			decodedNode.Category = lookup(compact.Lookups.Categories, *node.Category)
		}
		decoded.Nodes = append(decoded.Nodes, decodedNode)
	}

	for _, link := range compact.Links {
		decodedLink := GraphLink{
			Source: decodeEndpoint(link.Source, compact.Nodes),
			Target: decodeEndpoint(link.Target, compact.Nodes),
			Role:   decodeRole(link.Role, compact.Lookups.Roles),
			Type:   lookup(compact.Lookups.LinkTypes, link.Type),
		}
		if link.Category != nil {
			decodedLink.Category = lookup(compact.Lookups.Categories, *link.Category)
		}
		decoded.Links = append(decoded.Links, decodedLink)
	}

	return decoded, nil
}

// decodeEndpoint resolves a v2 integer node index to its string ID; v1
// payloads store the string ID directly.
func decodeEndpoint(value any, nodes []CompactNode) string {
	if idx, ok := asInt(value); ok {
		if idx >= 0 && idx < len(nodes) {
			return nodes[idx].ID
		}
		return ""
	}
	return stringify(value)
}

// decodeRole resolves a v2 role-dictionary index; v1 payloads store the role
// value (string or []string) inline.
func decodeRole(value any, roles []any) any {
	if idx, ok := asInt(value); ok {
		if idx >= 0 && idx < len(roles) {
			return roles[idx]
		}
		return nil
	}
	return value
}

// decodeImage expands a v2 "<prefixIdx>:<basename>" image reference; v1
// payloads (or values that never matched a prefix) pass through unchanged.
func decodeImage(value any, prefixes []string) any {
	s, ok := value.(string)
	if !ok || len(prefixes) == 0 {
		return value
	}
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return value
	}
	idx, err := strconv.Atoi(s[:colon])
	if err != nil || idx < 0 || idx >= len(prefixes) {
		return value
	}
	return prefixes[idx] + s[colon+1:]
}

func asInt(value any) (int, bool) {
	switch n := value.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

func stringify(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if value == nil {
		return ""
	}
	if n, err := json.Marshal(value); err == nil {
		if len(n) >= 2 && n[0] == '"' && n[len(n)-1] == '"' {
			var out string
			if err := json.Unmarshal(n, &out); err == nil {
				return out
			}
		}
	}
	return ""
}

func lookup(values []string, index int) string {
	if index < 0 || index >= len(values) {
		return ""
	}
	return values[index]
}
