package sarekpdf_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math"

	sarekpdf "github.com/Trace-Arc/sarek_pdf"
	"github.com/Trace-Arc/sarek_pdf/model"
)

// sourcePDF stands for a file the application already has.
var sourcePDF = []byte("%PDF-1.4\n" +
	"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
	"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
	"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]>>endobj\n" +
	"trailer<</Root 1 0 R>>")

// Draw a highlighted region and a pointer onto the first page of a PDF.
func ExampleCanvas() {
	doc, err := sarekpdf.OpenBytes(sourcePDF)
	if err != nil {
		log.Fatal(err)
	}
	ed := doc.Edit()
	page, _ := ed.Page(1)

	c := sarekpdf.NewCanvas()
	c.SetFillColor(model.Color{R: 255, G: 200})
	c.SetOpacity(1, 0.4)
	c.RoundedRect(72, 100, 200, 60, 8)
	c.Fill(sarekpdf.NonZero)

	c.SetStrokeColor(model.Color{R: 200})
	c.SetLineWidth(2)
	c.Arc(290, 130, 12, 0, 2*math.Pi)
	c.Stroke()

	if err := page.DrawCanvas(c); err != nil {
		log.Fatal(err)
	}
	var out bytes.Buffer
	if err := ed.Save(context.Background(), &out); err != nil {
		log.Fatal(err)
	}
	edited, err := sarekpdf.OpenBytes(out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(edited.NumPages(), "page")
	// Output: 1 page
}
