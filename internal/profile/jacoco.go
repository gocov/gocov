package profile

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
)

// JaCoCoParser parses JaCoCo XML reports (jacoco.xml), the standard
// coverage format of the JVM world — Maven/Gradle JaCoCo plugins, Kotlin
// and Android builds. Line elements carry covered (ci) and missed (mi)
// instruction counts; a line is covered when ci > 0. Aggregate reports
// with nested <group> elements are flattened.
type JaCoCoParser struct{}

type jacocoReport struct {
	XMLName  xml.Name        `xml:"report"`
	Groups   []jacocoGroup   `xml:"group"`
	Packages []jacocoPackage `xml:"package"`
}

type jacocoGroup struct {
	Groups   []jacocoGroup   `xml:"group"`
	Packages []jacocoPackage `xml:"package"`
}

type jacocoPackage struct {
	Name        string             `xml:"name,attr"`
	SourceFiles []jacocoSourceFile `xml:"sourcefile"`
}

type jacocoSourceFile struct {
	Name  string       `xml:"name,attr"`
	Lines []jacocoLine `xml:"line"`
}

type jacocoLine struct {
	Nr int `xml:"nr,attr"`
	MI int `xml:"mi,attr"`
	CI int `xml:"ci,attr"`
}

// Parse implements Parser. File paths are package-qualified
// ("com/example/Foo.java"); diff coverage matches them against
// repo-relative paths by suffix, so source roots like src/main/java
// need no configuration.
func (JaCoCoParser) Parse(r io.Reader) (*Profile, error) {
	var report jacocoReport
	if err := xml.NewDecoder(r).Decode(&report); err != nil {
		return nil, decodeError("jacoco", err)
	}

	files := map[string]map[int]int{} // path -> line -> summed ci
	var walk func(groups []jacocoGroup, packages []jacocoPackage) error
	walk = func(groups []jacocoGroup, packages []jacocoPackage) error {
		for _, pkg := range packages {
			for _, sf := range pkg.SourceFiles {
				if sf.Name == "" {
					return errors.New("jacoco: sourcefile without a name")
				}
				path := sf.Name
				if pkg.Name != "" {
					path = pkg.Name + "/" + sf.Name
				}
				lines := files[path]
				if lines == nil {
					lines = map[int]int{}
					files[path] = lines
				}
				for _, l := range sf.Lines {
					if l.Nr <= 0 || l.Nr > maxLineNumber {
						return fmt.Errorf("jacoco: malformed line number %d in %s", l.Nr, quote(path))
					}
					if l.MI < 0 || l.CI < 0 {
						return fmt.Errorf("jacoco: negative instruction count in %s line %d", quote(path), l.Nr)
					}
					if l.MI == 0 && l.CI == 0 {
						continue // not executable
					}
					lines[l.Nr] = addHits(lines[l.Nr], l.CI)
				}
			}
		}
		for _, g := range groups {
			if err := walk(g.Groups, g.Packages); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(report.Groups, report.Packages); err != nil {
		return nil, err
	}

	return fromLineHits("jacoco", files)
}
