package libvirt

import (
	"bytes"
	"encoding/xml"
)

// element is a piece of XML: its name, its attributes as name, value, name,
// value, and what is in it. Go's encoder writes it, so no value can break it.
type element struct {
	name       string
	attributes []string
	content    []any // elements and strings
}

// el makes an element.
func el(name string, attributes ...string) func(content ...any) element {
	return func(content ...any) element { return element{name, attributes, content} }
}

// render returns the XML of an element.
func render(e element) ([]byte, error) {
	var b bytes.Buffer
	encoder := xml.NewEncoder(&b)
	if err := e.write(encoder); err != nil {
		return nil, err
	}
	err := encoder.Close()
	return b.Bytes(), err
}

func (e element) write(encoder *xml.Encoder) error {
	start := xml.StartElement{Name: xml.Name{Local: e.name}}
	for i := 0; i < len(e.attributes); i += 2 {
		start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: e.attributes[i]}, Value: e.attributes[i+1]})
	}
	if err := encoder.EncodeToken(start); err != nil {
		return err
	}
	for _, c := range e.content {
		var err error
		switch c := c.(type) {
		case element:
			err = c.write(encoder)
		case string:
			err = encoder.EncodeToken(xml.CharData(c))
		}
		if err != nil {
			return err
		}
	}
	return encoder.EncodeToken(start.End())
}
