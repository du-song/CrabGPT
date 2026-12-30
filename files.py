"""Read or create a single in-memory attachment. No paths come from chat."""
import csv
import io
import json
import math
import os
import re
import resource
import sys
import time
import zipfile
from contextlib import ExitStack
from xml.sax.saxutils import escape

resource.setrlimit(resource.RLIMIT_CPU, (16, 18))
resource.setrlimit(resource.RLIMIT_FSIZE, (32 << 20, 32 << 20))
MAX_TEXT = 80000

def check_office(data):
    with zipfile.ZipFile(io.BytesIO(data)) as z:
        entries = z.infolist()
        if len(entries) > 2000 or sum(x.file_size for x in entries) > 48 << 20:
            raise ValueError("oversized archive")
        for entry in entries:
            if entry.filename.lower().endswith(("vbaproject.bin", ".exe")):
                raise ValueError("unsupported active content")
            if entry.filename.endswith((".xml", ".rels")):
                xml = z.read(entry).replace(b"\0", b"")
                if b"<!DOCTYPE" in xml or b"<!ENTITY" in xml:
                    raise ValueError("unsupported XML")

def pdf_lines(data):
    resource.setrlimit(resource.RLIMIT_AS, (768 << 20, 768 << 20))
    from pypdf import PdfReader
    pdf = PdfReader(io.BytesIO(data))
    if pdf.is_encrypted:
        raise ValueError("encrypted")
    tessdata = os.environ.get("CRAB_TESSDATA")
    deadline = time.monotonic() + 13
    attempted = 0
    skipped = 0
    found = False
    with ExitStack() as stack:
        for n, page in enumerate(pdf.pages, 1):
            text = (page.extract_text() or "").strip()
            if text:
                found = True
                yield f"[Page {n}]\n{text}"
                continue
            if not tessdata or attempted >= 4 or time.monotonic() >= deadline:
                skipped += 1
                continue
            if not attempted:
                import pypdfium2
                import tesserocr
                os.nice(5)
                rendered = pypdfium2.PdfDocument(data)
                stack.callback(rendered.close)
                api = stack.enter_context(tesserocr.PyTessBaseAPI(
                    path=tessdata, lang="eng+chi_sim+chi_tra", psm=tesserocr.PSM.AUTO))
            attempted += 1
            with ExitStack() as page_stack:
                canvas = rendered[n-1]
                page_stack.callback(canvas.close)
                w, h = canvas.get_size()
                scale = min(2.0, 3200 / max(w, h), math.sqrt(4_000_000 / (w*h)))
                bitmap = canvas.render(scale=scale, grayscale=True)
                page_stack.callback(bitmap.close)
                api.SetImage(bitmap.to_pil())
                if not api.Recognize(timeout=max(1, min(3000, int(1000*(deadline-time.monotonic()))))):
                    skipped += 1
                    continue
                text = api.GetUTF8Text().strip()
                if text:
                    found = True
                    yield f"[Page {n}, OCR, may be incomplete]\n{text}"
                else:
                    skipped += 1
    if found and skipped:
        yield f"[Partial extraction: {skipped} page(s) without readable text. OCR limited to four pages.]"

def lines(data, kind):
    if kind in ("docx", "xlsx", "pptx"):
        check_office(data)
    stream = io.BytesIO(data)
    if kind == "pdf":
        yield from pdf_lines(data)
    elif kind == "docx":
        from docx import Document
        from docx.text.paragraph import Paragraph
        doc = Document(stream)
        for item in doc.iter_inner_content():
            if isinstance(item, Paragraph):
                yield item.text
            else:
                for row in item.rows:
                    yield "\t".join(cell.text for cell in row.cells)
    elif kind == "pptx":
        from pptx import Presentation
        for number,slide in enumerate(Presentation(stream).slides,1):
            yield f"[Slide {number}]"
            for shape in slide.shapes:
                if shape.has_text_frame:
                    yield shape.text
                if shape.has_table:
                    for row in shape.table.rows:
                        yield "\t".join(c.text for c in row.cells)
    elif kind == "xlsx":
        from openpyxl import load_workbook
        wb = load_workbook(stream, read_only=True, data_only=False, keep_links=False)
        for sheet in wb.worksheets:
            yield "[Sheet "+sheet.title+"]"
            if (sheet.max_column or 0)>512 or (sheet.max_row or 0)>100000:
                raise ValueError("oversized sheet")
            for i,row in enumerate(sheet.iter_rows(values_only=True),1):
                cells = "\t".join("" if v is None else str(v) for v in row).rstrip()
                if cells:
                    yield f"{i}\t{cells}"
        wb.close()
    else:
        yield data.decode("utf-8-sig")

def extract(data, kind):
    text = io.StringIO()
    for line in lines(data, kind):
        if not line.strip():
            continue
        space = MAX_TEXT - text.tell()
        text.write(line[:space])
        if len(line) >= space:
            text.write("\n[Truncated at 80,000 characters. Send a smaller excerpt for the rest.]")
            break
        text.write("\n")
    return text.getvalue().strip().encode()

def cells(raw):
    rows = json.loads(raw)
    if not isinstance(rows,list) or not 1<=len(rows)<=5000:
        raise ValueError("rows")
    for row in rows:
        if not isinstance(row,list) or not 1<=len(row)<=100:
            raise ValueError("columns")
        for x in row:
            if isinstance(x,(list,dict)) or len(str(x))>32000:
                raise ValueError("cell")
    return rows

def render(text,kind):
    buf=io.BytesIO()
    if kind in ("xlsx","csv"):
        rows=cells(text)
        if kind=="csv":
            output=io.StringIO(newline="")
            writer=csv.writer(output)
            for row in rows:
                writer.writerow(["'"+v if isinstance(v,str) and v.lstrip().startswith(("=","+","-","@")) else v for v in row])
            return output.getvalue().encode("utf-8-sig")
        import xlsxwriter
        book=xlsxwriter.Workbook(buf,{"in_memory":True,"strings_to_formulas":False,"strings_to_urls":False})
        sheet=book.add_worksheet("Data")
        header=book.add_format({"bold":True,"font_color":"#FFFFFF","bg_color":"#14574F","valign":"vcenter"})
        body=book.add_format({"valign":"top","text_wrap":True})
        stripe=book.add_format({"valign":"top","text_wrap":True,"bg_color":"#EFF7F5"})
        widths={}
        for i,row in enumerate(rows):
            sheet.write_row(i,0,row,header if i==0 else (stripe if i%2==0 else body))
            for k,value in enumerate(row):
                widths[k]=max(widths.get(k,12), min(55,len(str(value))+4))
        for k,width in widths.items():
            sheet.set_column(k,k,width)
        sheet.set_row(0,24)
        sheet.freeze_panes(1,0)
        if len(rows)>1:
            sheet.autofilter(0,0,len(rows)-1,max(widths))
        book.close()
    elif kind=="docx":
        from docx import Document
        from docx.shared import Pt,RGBColor
        d=Document()
        d.styles["Normal"].font.size=Pt(11)
        for name in ("Title","Heading 1","Heading 2","Heading 3"):
            d.styles[name].font.color.rgb=RGBColor.from_string("14574F")
        for line in text.splitlines():
            line=line.strip().replace("**","")
            if not line:continue
            match=re.match(r"^(#{1,3}) (.+)",line)
            if match:d.add_heading(match[2],len(match[1])-1)
            elif line.startswith(("- ","* ")):d.add_paragraph(line[2:],style="List Bullet")
            else:d.add_paragraph(line)
        d.save(buf)
    elif kind=="pdf":
        from reportlab.lib.styles import getSampleStyleSheet
        from reportlab.platypus import SimpleDocTemplate,Paragraph
        from reportlab.pdfbase import pdfmetrics
        from reportlab.pdfbase.cidfonts import UnicodeCIDFont
        styles=getSampleStyleSheet()
        for key in ("Title","Heading1","Heading2","BodyText"):
            styles[key].spaceAfter=8
            if re.search("[\u3000-\u9fff]",text):
                pdfmetrics.registerFont(UnicodeCIDFont("STSong-Light"))
                styles[key].fontName="STSong-Light"
                styles[key].wordWrap="CJK"
        story=[]
        for line in text.splitlines():
            line=line.strip().replace("**","")
            if not line:continue
            match=re.match(r"^(#{1,3}) (.+)",line)
            key=("Title","Heading1","Heading2")[len(match[1])-1] if match else "BodyText"
            story.append(Paragraph(escape(match[2] if match else line),styles[key]))
        SimpleDocTemplate(buf, leftMargin=54,rightMargin=54,topMargin=56,bottomMargin=56).build(story)
    else:
        return text.encode()
    return buf.getvalue()

def sheet_rows(data,kind):
    # The runner receives structured values without recalculating formulas.
    if kind=="xlsx":
        check_office(data)
        from openpyxl import load_workbook
        book=load_workbook(io.BytesIO(data),read_only=True,data_only=False,keep_links=False)
        sheets=((s.title,s.iter_rows(values_only=True)) for s in book.worksheets)
    else:
        sheets=[("Data",csv.reader(io.StringIO(data.decode("utf-8-sig")),delimiter="\t" if kind=="tsv" else ","))]
    result=[]
    used=0
    cells=0
    for name,rows in sheets:
        values=[]
        for row in rows:
            cells+=len(row)
            used+=len(json.dumps(row,default=str))
            if cells>250000 or used>4000000:
                raise ValueError("spreadsheet too large for structured access")
            values.append(row)
        result.append({"name":name,"rows":values})
    return json.dumps(result,default=str,allow_nan=False).encode()

def chart(data):
    import math
    from PIL import Image, ImageDraw, ImageFont
    spec=json.loads(data)
    rows=spec["rows"]
    style=spec.get("type","bar")
    if style not in ("bar","line") or not isinstance(rows,list) or not 1<=len(rows)<=40:
        raise ValueError("chart")
    points=[]
    for row in rows:
        if not isinstance(row,list) or len(row)!=2 or isinstance(row[1],bool):
            raise ValueError("row")
        value=float(row[1])
        if not math.isfinite(value) or abs(value)>1e20:
            raise ValueError("number")
        points.append((" ".join(str(row[0]).split())[:32],value))
    w,h=1200, (190+max(4,len(points))*66 if style=="bar" else 760)
    image=Image.new("RGB",(w,h),"#F8FAF8")
    draw=ImageDraw.Draw(image)
    ink="#112F37"
    teal="#137B73"
    rust="#C95333"
    grid="#D1DDD9"
    def label(x,y,s,size=25,anchor="lm",color=ink,limit=1090):
        f=ImageFont.load_default(size=size)
        while len(s)>1 and draw.textlength(s,font=f)>limit:
            s=s[:-2]+"…"
        draw.text((x,y),s,fill=color,font=f,anchor=anchor)
    label(50,59," ".join(str(spec.get("title") or "Chart").split())[:120],42)
    draw.line((50,108,w-50,108),fill=grid,width=2)
    low=min(0,min(y for _,y in points))
    high=max(0,max(y for _,y in points))
    if low==high:high=1
    if style=="bar":
        def pos(v):return round(365+620*(v-low)/(high-low))
        for i,(name,value) in enumerate(points):
            y=158+i*66
            label(50,y,name,limit=290)
            left,right=sorted([pos(0),pos(value)])
            if right>left:draw.rectangle((left,y-16,right,y+16),fill=teal if value>=0 else rust)
            label(1150,y,format(value,",.6g"),anchor="rm",limit=150)
        draw.line((pos(0),130,pos(0),186+66*(len(points)-1)),fill=ink,width=2)
    else:
        for i in range(6):
            v=low+(high-low)*i/5
            y=630-i*92
            label(135,y,format(v,",.5g"),22,"rm",limit=130)
            draw.line((160,y,1120,y),fill=grid,width=2)
        xy=[(160+960*i/max(1,len(points)-1),630-460*(v-low)/(high-low)) for i,(_,v) in enumerate(points)]
        if len(xy)>1:draw.line(xy,fill=teal,width=5)
        ticks={round(i*(len(points)-1)/min(6,max(1,len(points)-1))) for i in range(min(7,len(points)))}
        for i,(x,y) in enumerate(xy):
            draw.ellipse((x-7,y-7,x+7,y+7),fill=teal)
            if i in ticks:label(x,676,points[i][0],20,"mm",limit=116)
    buf=io.BytesIO()
    image.save(buf,format="PNG")
    return buf.getvalue()

if __name__=="__main__":
    op,fmt=sys.argv[1:]
    data=sys.stdin.buffer.read((16<<20)+1)
    if len(data)>16<<20:sys.exit(2)
    if op=="chart":
        result=chart(data)
    elif op=="rows":
        result=sheet_rows(data,fmt)
    else:
        result=extract(data,fmt) if op=="read" else render(data.decode(),fmt)
    if not result or len(result)>16<<20:sys.exit(3)
    sys.stdout.buffer.write(result)
