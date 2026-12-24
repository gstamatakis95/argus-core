// Dates said in words.

package knowledge

import "testing"

// TestDateValue reads values against Thursday 25 May 2023.
func TestDateValue(t *testing.T) {
	for in, want := range map[string]string{
		"last Friday": "2023-05-19", "Friday": "2023-05-19", "next Friday": "2023-05-26", "this Friday": "2023-05-26",
		"last Thursday": "2023-05-18", "Thursday": "2023-05-25", "last weekend": "2023-05-20 to 2023-05-21",
		"yesterday": "2023-05-24", "two days ago": "2023-05-23", "last week": "2023-05-15 to 2023-05-21",
		"last month": "2023-04", "next month": "2023-06",
		"Last year": "2022", "in 2019": "2019", "June 2023": "2023-06",
		"the week before last": "2023-05-08 to 2023-05-14", "3 June": "2023-06-03", "2023-05-07": "2023-05-07",
		"7 May 2023": "7 May 2023", "last summer or so": "last summer or so", "a few years": "a few years",
		"every Friday": "every Friday", "best day ever": "best day ever", "": "",
	} {
		if got := DateValue(in, "2023-05-25T13:00:00Z"); got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
	if got := DateValue("last Friday", ""); got != "last Friday" {
		t.Errorf("without a day to count from: %q", got)
	}
}

// TestTextValue turns only a time that is counted from the day of the source into a date.
func TestTextValue(t *testing.T) {
	for in, want := range map[string]string{"yesterday": "2023-05-07", "last year": "2022", "Friday": "Friday",
		"June 2023": "June 2023", "two days ago": "2023-05-06", "last chance": "last chance", "": ""} {
		if got := TextValue(in, "2023-05-08"); got != want {
			t.Errorf("%q is %q, not %q", in, got, want)
		}
	}
}
