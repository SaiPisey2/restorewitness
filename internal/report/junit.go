package report

import (
	"encoding/xml"
	"fmt"
)

type junitSuite struct {
	XMLName  xml.Name    `xml:"testsuite"`
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Errors   int         `xml:"errors,attr"`
	Skipped  int         `xml:"skipped,attr"`
	Time     float64     `xml:"time,attr"`
	Cases    []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name    string    `xml:"name,attr"`
	Class   string    `xml:"classname,attr"`
	Time    float64   `xml:"time,attr"`
	Failure *junitMsg `xml:"failure,omitempty"`
	Error   *junitMsg `xml:"error,omitempty"`
	Skipped *struct{} `xml:"skipped,omitempty"`
}

type junitMsg struct {
	Message string `xml:"message,attr"`
}

// RenderJUnit renders junit.xml: one testcase per check, then rto and rpo.
func RenderJUnit(r *Report) ([]byte, error) {
	s := junitSuite{Name: "restorewitness/" + r.Drill}
	class := "restorewitness." + r.Drill
	for _, c := range r.Checks {
		tc := junitCase{Name: c.Name, Class: class, Time: c.DurationSeconds}
		switch c.Status {
		case "fail":
			tc.Failure = &junitMsg{Message: c.Message}
		case "error":
			tc.Error = &junitMsg{Message: c.Message}
		case "skipped":
			tc.Skipped = &struct{}{}
		}
		s.Cases = append(s.Cases, tc)
	}
	s.Cases = append(s.Cases,
		objectiveCase(r, "rto", r.Measured.RTOSeconds, r.Objectives.RTOSeconds),
		objectiveCase(r, "rpo", r.Measured.BackupAgeSeconds, r.Objectives.RPOSeconds))
	for _, tc := range s.Cases {
		s.Tests++
		s.Time += tc.Time
		switch {
		case tc.Failure != nil:
			s.Failures++
		case tc.Error != nil:
			s.Errors++
		case tc.Skipped != nil:
			s.Skipped++
		}
	}
	out, err := xml.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(out, '\n')...), nil
}

func objectiveCase(r *Report, name string, measured *float64, objective float64) junitCase {
	tc := junitCase{Name: name, Class: "restorewitness." + r.Drill}
	switch {
	case measured == nil && r.Verdict == Error:
		tc.Error = &junitMsg{Message: name + " not measured: drill errored"}
	case measured == nil:
		tc.Failure = &junitMsg{Message: name + " not measured"}
	case *measured > objective:
		tc.Failure = &junitMsg{Message: fmt.Sprintf("%s measured %.1fs exceeds objective %.1fs", name, *measured, objective)}
	}
	return tc
}
