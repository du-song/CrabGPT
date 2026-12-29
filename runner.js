// Only the parent process opens files. The length-prefixed pipe carries requests
// and replies, never shell commands or host paths.
const encode = new TextEncoder();
const decode = new TextDecoder();
function receive(size) {
  const bytes = new Uint8Array(size);
  let off = 0;
  while (off < size) {
    const n = Deno.stdin.readSync(bytes.subarray(off));
    if (!n) throw Error("Workspace disconnected");
    off += n;
  }
  return bytes;
}
function response() {
  const size = new DataView(receive(4).buffer).getUint32(0);
  const result = JSON.parse(decode.decode(receive(size)));
  if (result.error) throw Error(result.error);
  return result;
}
function send(data) {
  let off = 0;
  while (off < data.length) off += Deno.stdout.writeSync(data.subarray(off));
}
function request(message) {
  const data = encode.encode(JSON.stringify(message));
  const size = new Uint8Array(4);
  new DataView(size.buffer).setUint32(0, data.length);
  send(size);
  send(data);
  return response();
}
function input({id,name,raw,text,sheets}) {
  let buffer;
  const bytes = () => buffer ??= Uint8Array.fromBase64(raw);
  return {id,name,bytes,sheets:sheets||[],rows:sheets?.[0]?.rows,
    get text(){return text || decode.decode(bytes())}};
}
const {source,inputs,catalog} = response();
const files = (inputs || []).map(input);
const workspace = Object.freeze({
  list() { return (catalog || []).map(item=>({...item})); },
  read(ref) {
    return input(request({op:"read",ref:String(ref?.id ?? ref)}));
  },
  search(term) {
    const needle = String(term).trim().toLowerCase();
    if (!needle) throw Error("Specify a search phrase");
    const hits = [];
    let checked = 0;
    let bytes = 0;
    const entries = workspace.list();
    for (const item of entries) {
      if (hits.length >= 15 || checked >= 90) break;
      const named = item.name.toLowerCase().includes(needle);
      const readable = /\.(txt|md|pdf|docx|xlsx|pptx|csv|tsv|json|jsonl|js|py|xml|html|log|go|ts|yaml|yml|sql)$/i.test(item.name);
      if (!named && readable && bytes+item.size>67108864) break;
      checked++;
      let snippet = "";
      if (readable && !named) {
        bytes += item.size;
        const text = workspace.read(item).text;
        const at = text.toLowerCase().indexOf(needle);
        if (at !== -1) snippet = text.slice(Math.max(0,at-45),at+90).replace(/\s+/g," ");
      }
      if (named || snippet) hits.push("#"+item.id+" "+item.name+(snippet?" — "+snippet:""));
    }
    const head = "Checked "+checked+" of "+entries.length+" files (extracted text may be partial).";
    return head+"\n"+(hits.join("\n")||"No matches found.");
  },
  chart(name,rows,title="",type="bar") {
    const data = encode.encode(JSON.stringify({rows,title,type})).toBase64();
    return request({op:"chart",name,data}).name;
  },
  write(name,content) {
    if (Array.isArray(content) && /\.(xlsx|csv)$/i.test(name)) {
      return request({op:"table",name,data:encode.encode(JSON.stringify(content)).toBase64()}).name;
    }
    if (typeof content === "string") content = encode.encode(content);
    if (!(content instanceof Uint8Array)) throw TypeError("Use text or a Uint8Array");
    if (content.length > 16777216) throw RangeError("Output exceeds 16 MiB");
    return request({op:"write",name,data:content.toBase64()}).name;
  }
});
for (const method of ["log","info","debug","dir","table"]) console[method] = console.error.bind(console);
const F = Object.getPrototypeOf(async function(){}).constructor;
try {
  const value = await new F("files","file","workspace",source)(files,files[0],workspace);
  if (value !== undefined) console.log(value);
} catch(e) { console.error(String(e)); Deno.exitCode = 1; }
