package tools

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// SearXNG's result templates share the landing page URL. Media links are
// separate targets, never downloads triggered by rendering a search.
type mediaMetadata struct {
	Image      sourceText      `json:"img_src"`
	Thumbnail  sourceText      `json:"thumbnail_src"`
	Thumb      sourceText      `json:"thumbnail"`
	File       sourceText      `json:"embedded"`
	Audio      sourceText      `json:"audio_src"`
	Player     sourceText      `json:"iframe_src"`
	Resolution sourceText      `json:"resolution"`
	Format     sourceText      `json:"img_format"`
	License    sourceText      `json:"license"`
	LicenseURL sourceText      `json:"license_url"`
	Source     sourceText      `json:"source"`
	FileSize   sourceText      `json:"filesize"`
	Size       sourceText      `json:"size"`
	Filename   sourceText      `json:"filename"`
	MIME       sourceText      `json:"mimetype"`
	Length     sourceText      `json:"length"`
	Views      sourceText      `json:"views"`
	Latitude   sourceText      `json:"latitude"`
	Longitude  sourceText      `json:"longitude"`
	Address    json.RawMessage `json:"address"`
}

func mediaURL(raw sourceText, base *url.URL) string {
	// Some adapters send inline data or markup in thumbnail and embedded.
	// Resolve root-relative and scheme-relative URLs, never arbitrary text.
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, "/") {
		return sourceURL(s, base)
	}
	return sourceURL(s, nil)
}

func (m mediaMetadata) details() string {
	var fields []string
	add := func(label string, value sourceText) {
		if s := snippetText(string(value)); s != "" {
			fields = append(fields, label+s)
		}
	}
	add("", m.Filename)
	add("", m.MIME)
	add("", m.Resolution)
	add("", m.Format)
	if m.FileSize != "" {
		add("", m.FileSize)
	} else {
		add("", m.Size)
	}
	add("Source: ", m.Source)
	add("Reported license: ", m.License)
	if link := sourceURL(string(m.LicenseURL), nil); link != "" {
		fields = append(fields, "License URL: "+link)
	}
	if m.Length != "" {
		length := m.Length
		if _, err := strconv.ParseFloat(string(length), 64); err == nil {
			length += " s"
		}
		add("Duration: ", length)
	}
	add("Views: ", m.Views)
	if m.Latitude != "" && m.Longitude != "" {
		lat, e := strconv.ParseFloat(string(m.Latitude), 64)
		lon, f := strconv.ParseFloat(string(m.Longitude), 64)
		if e == nil && f == nil && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
			add("Coordinates: ", m.Latitude+", "+m.Longitude)
		}
	}
	if len(m.Address) > 0 {
		var addr map[string]sourceText
		if json.Unmarshal(m.Address, &addr) == nil {
			var parts []string
			for _, k := range []string{"name", "house_number", "road", "locality", "postcode", "region", "country"} {
				if v := snippetText(string(addr[k])); v != "" && (len(parts) == 0 || v != parts[len(parts)-1]) {
					parts = append(parts, v)
				}
			}
			add("Address: ", sourceText(strings.Join(parts, ", ")))
		} else {
			var text sourceText
			if json.Unmarshal(m.Address, &text) == nil {
				add("Address: ", text)
			}
		}
	}
	return strings.Join(fields, " · ")
}

func (m mediaMetadata) links(base *url.URL) []resultLink {
	preview := mediaURL(m.Thumbnail, base)
	if preview == "" {
		preview = mediaURL(m.Thumb, base)
	}
	return []resultLink{
		{"image", "Image", mediaURL(m.Image, base)},
		{"preview", "Preview", preview},
		{"file", "File", mediaURL(m.File, base)},
		{"audio", "Audio", mediaURL(m.Audio, base)},
		{"player", "Player", mediaURL(m.Player, base)},
	}
}

type resultLink struct{ suffix, label, raw string }

type searchAnswer struct {
	Answer, Engine, URL, Service sourceText
	Translations                 []struct{ Text, Transliteration sourceText }
	Current                      weatherItem
	Forecasts                    []weatherItem
}

type weatherItem struct {
	Summary, Condition sourceText
	Location           struct{ Name sourceText }
	Temperature        struct{ Val, Unit sourceText }
	DateTime           struct{ DateTime sourceText }
}

func (item weatherItem) text() string {
	if summary := strings.TrimSpace(string(item.Summary)); summary != "" {
		return summary
	}
	var fields []string
	if item.Location.Name != "" {
		fields = append(fields, string(item.Location.Name))
	}
	if item.Temperature.Val != "" {
		fields = append(fields, string(item.Temperature.Val+" "+item.Temperature.Unit))
	}
	if item.Condition != "" {
		fields = append(fields, string(item.Condition))
	}
	return strings.Join(fields, ", ")
}

func (a searchAnswer) text() string {
	if text := strings.TrimSpace(string(a.Answer)); text != "" {
		return text
	}
	var parts []string
	for _, translation := range a.Translations[:min(6, len(a.Translations))] {
		if text := strings.TrimSpace(string(translation.Text)); text != "" {
			if reading := strings.TrimSpace(string(translation.Transliteration)); reading != "" {
				text += " (" + reading + ")"
			}
			parts = append(parts, text)
		}
	}
	if len(parts) > 0 {
		return "Translations: " + strings.Join(parts, " / ")
	}
	if current := a.Current.text(); current != "" {
		parts = append(parts, current)
	}
	for _, forecast := range a.Forecasts[:min(5, len(a.Forecasts))] {
		if text := forecast.text(); text != "" {
			if date := strings.TrimSpace(string(forecast.DateTime.DateTime)); date != "" {
				text = date + " " + text
			}
			parts = append(parts, "Forecast: "+text)
		}
	}
	return strings.Join(parts, " · ")
}

// Answers can arrive without ordinary results. Keep their attribution and
// engine warnings. A bad optional card must not invalidate the entire search.
func (sr searxResponse) cards() string {
	var b strings.Builder
	for _, raw := range sr.Answers[:min(4, len(sr.Answers))] {
		var a searchAnswer
		if err := json.Unmarshal(raw, &a); err != nil && len(raw) > 0 && raw[0] != '{' {
			_ = json.Unmarshal(raw, &a.Answer)
		}
		text := snippetText(a.text())
		if text == "" {
			continue
		}
		fmt.Fprintf(&b, "Answer: %s", text)
		if service := snippetText(string(a.Service)); service != "" && a.Service != a.Engine {
			fmt.Fprintf(&b, " [%s]", service)
		}
		if engine := snippetText(string(a.Engine)); engine != "" {
			fmt.Fprintf(&b, " [%s]", engine)
		}
		if u := sourceURL(string(a.URL), nil); u != "" {
			fmt.Fprintf(&b, " %s", u)
		}
		b.WriteByte('\n')
	}
	for _, raw := range sr.Infoboxes[:min(2, len(sr.Infoboxes))] {
		var box struct {
			Infobox, Content, Engine, ID sourceText
			Attributes                   []struct{ Label, Value sourceText }
			URLs                         []struct{ Title, URL sourceText }
		}
		if json.Unmarshal(raw, &box) != nil {
			continue
		}
		heading := snippetText(string(box.Infobox))
		content := snippetText(string(box.Content))
		if heading == "" && content == "" {
			continue
		}
		fmt.Fprintf(&b, "Infobox: %s", heading)
		if engine := snippetText(string(box.Engine)); engine != "" {
			fmt.Fprintf(&b, " [%s]", engine)
		}
		if content != "" {
			fmt.Fprintf(&b, "\n   %s", content)
		}
		for _, attr := range box.Attributes[:min(6, len(box.Attributes))] {
			if val := snippetText(string(attr.Value)); val != "" {
				fmt.Fprintf(&b, "\n   %s: %s", snippetText(string(attr.Label)), val)
			}
		}
		if u := sourceURL(string(box.ID), nil); u != "" {
			fmt.Fprintf(&b, "\n   %s", u)
		}
		for _, link := range box.URLs[:min(3, len(box.URLs))] {
			if u := sourceURL(string(link.URL), nil); u != "" {
				fmt.Fprintf(&b, "\n   %s %s", snippetText(string(link.Title)), u)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// Build the same single-file API request for the permission preview and
// the approved fetch. Never forward arbitrary query parameters or hosts.
func commonsLicenseURL(raw string) (string, error) {
	invalid := fmt.Errorf("license requires a Wikimedia Commons file page or numeric curid URL")
	u, err := url.Parse(sourceURL(raw, nil))
	if err != nil || !strings.EqualFold(u.Host, "commons.wikimedia.org") {
		return "", invalid
	}
	q := url.Values{
		"action": {"query"}, "format": {"json"}, "formatversion": {"2"},
		"prop": {"imageinfo"}, "iiprop": {"extmetadata"},
		"iiextmetadatafilter": {"LicenseShortName|LicenseUrl|UsageTerms|AttributionRequired|Restrictions|Artist|Credit|Copyrighted"},
	}
	switch {
	case strings.HasPrefix(u.Path, "/wiki/File:"):
		title := strings.TrimPrefix(u.Path, "/wiki/")
		if strings.TrimSpace(title[len("File:"):]) == "" || strings.ContainsAny(title, "|\r\n\x00\x1f") {
			return "", invalid
		}
		q.Set("titles", title)
	case u.Path == "/w/index.php":
		id, err := strconv.ParseUint(u.Query().Get("curid"), 10, 64)
		if err != nil || id == 0 {
			return "", invalid
		}
		q.Set("pageids", strconv.FormatUint(id, 10))
	default:
		return "", invalid
	}
	return "https://commons.wikimedia.org/w/api.php?" + q.Encode(), nil
}

// Keep the source's terms and attribution. An absent field establishes
// nothing about the copyright status of a work.
func commonsLicenseText(body []byte) (string, error) {
	var reply struct {
		Error *struct{ Info string }
		Query struct {
			Pages []struct {
				Title     string
				ImageInfo []struct {
					ExtMetadata map[string]struct{ Value sourceText }
				}
			}
		}
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("could not read Commons license metadata: %w", err)
	}
	if reply.Error != nil {
		return "", fmt.Errorf("Commons API error: %s", snippetText(reply.Error.Info))
	}
	if len(reply.Query.Pages) != 1 || len(reply.Query.Pages[0].ImageInfo) == 0 {
		return "", fmt.Errorf("Commons returned no file information")
	}
	page := reply.Query.Pages[0]
	meta := page.ImageInfo[0].ExtMetadata
	var b strings.Builder
	fmt.Fprintf(&b, "Reported by Wikimedia Commons for %s", snippetText(page.Title))
	if meta["LicenseShortName"].Value == "" && meta["UsageTerms"].Value == "" {
		b.WriteString("\nNo license name or terms supplied.")
	}
	for _, key := range []string{"LicenseShortName", "LicenseUrl", "UsageTerms", "AttributionRequired", "Restrictions", "Copyrighted", "Artist", "Credit"} {
		if v := meta[key].Value; v != "" {
			fmt.Fprintf(&b, "\n%s: %s", key, v)
		}
	}
	return b.String(), nil
}
