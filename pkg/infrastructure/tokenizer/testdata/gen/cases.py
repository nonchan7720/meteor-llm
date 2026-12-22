"""The Messages requests whose token estimates are compared with LiteLLM's: images of each format
LiteLLM reads, documents, server tool blocks and tool changes. Writes them to the file named."""

import base64, json, struct, sys
def b64(b): return base64.b64encode(b).decode()
def png(w,h): return b"\x89PNG\r\n\x1a\n" + b"\x00\x00\x00\rIHDR" + struct.pack(">LL", w, h) + b"\x08\x02\x00\x00\x00" + b"\x00"*8
def gif(w,h): return b"GIF89a" + struct.pack("<HH", w, h) + b"\x00"*8
def jpeg(w,h, extra=b""):
    app0 = b"\xff\xe0" + struct.pack(">H", 16) + b"JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"
    dht = b"\xff\xc4" + struct.pack(">H", 5) + b"\x00\x00\x00"
    sof = b"\xff\xff\xc0" + struct.pack(">H", 17) + b"\x08" + struct.pack(">HH", h, w) + b"\x03" + b"\x00"*9
    return b"\xff\xd8" + app0 + extra + dht + sof + b"\xff\xd9"
def webp_vp8x(w,h): return b"RIFF" + b"\x00"*4 + b"WEBP" + b"VP8X" + struct.pack("<I", 10) + b"\x00"*4 + (w-1).to_bytes(3,"little") + (h-1).to_bytes(3,"little") + b"\x00"*4
def webp_vp8(w,h): return b"RIFF" + b"\x00"*4 + b"WEBP" + b"VP8 " + struct.pack("<I", 10) + b"\x00"*6 + struct.pack("<HH", w, h) + b"\x00"*4
def webp_vp8l(w,h):
    bits = (w-1) | ((h-1) << 14)
    return b"RIFF" + b"\x00"*4 + b"WEBP" + b"VP8L" + struct.pack("<I", 10) + b"\x2f" + struct.pack("<I", bits) + b"\x00"*4
def webp_other(): return b"RIFF" + b"\x00"*4 + b"WEBP" + b"ALPH" + b"\x00"*20
def img(data, media="image/png", **kw):
    src = {"type":"base64","data":data}
    if media is not None: src["media_type"]=media
    return {"type":"image","source":src}
def msg(*blocks): return [{"role":"user","content":list(blocks)}]
hi = {"type":"text","text":"hi"}
C = {}
C["png 800x600"] = msg(img(b64(png(800,600))), hi)
C["png 4000x1000"] = msg(img(b64(png(4000,1000))), hi)
C["png 100x3000"] = msg(img(b64(png(100,3000))), hi)
C["png zero width"] = msg(img(b64(png(0,600))), hi)
C["png truncated"] = msg(img(b64(png(800,600)[:20])), hi)
C["gif 100x50"] = msg(img(b64(gif(100,50)), "image/gif"), hi)
C["jpeg 1024x768"] = msg(img(b64(jpeg(1024,768)), "image/jpeg"), hi)
C["jpeg after a comment"] = msg(img(b64(jpeg(2000,2000, b"\xff\xfe" + struct.pack(">H", 6) + b"abcd")), "image/jpeg"), hi)
C["jpeg truncated"] = msg(img(b64(jpeg(1024,768)[:30]), "image/jpeg"), hi)
C["webp vp8x 1920x1080"] = msg(img(b64(webp_vp8x(1920,1080)), "image/webp"), hi)
C["webp vp8 640x480"] = msg(img(b64(webp_vp8(640,480)), "image/webp"), hi)
C["webp vp8l 300x200"] = msg(img(b64(webp_vp8l(300,200)), "image/webp"), hi)
C["webp other chunk"] = msg(img(b64(webp_other()), "image/webp"), hi)
C["heic"] = msg(img(b64(b"\x00\x00\x00\x18ftypheic" + b"\x00"*20), "image/heic"), hi)
s = b64(png(800,600))
C["base64 with a newline"] = msg(img(s[:8] + "\n" + s[8:]), hi)
C["base64 without padding"] = msg(img(b64(png(800,600) + b"x").rstrip("=")), hi)
C["base64 with an extra pad"] = msg(img(s + "="), hi)
C["no media type"] = msg(img(s, None), hi)
C["empty media type"] = msg(img(s, ""), hi)
C["other media type"] = msg(img(s, "application/octet-stream"), hi)
C["empty data"] = msg(img("", "image/png"), hi)
C["url image"] = msg({"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}, hi)
C["file image"] = msg({"type":"image","source":{"type":"file","file_id":"file_1"}}, hi)
C["image without a source"] = msg({"type":"image"}, hi)
C["image source without a type"] = msg({"type":"image","source":{"data":s}}, hi)
C["document text"] = msg({"type":"document","title":"Report","context":"Quarterly numbers","source":{"type":"text","media_type":"text/plain","data":"Sales went up by ten percent."}}, hi)
C["document content string"] = msg({"type":"document","source":{"type":"content","content":"Some content here."}}, hi)
C["document content blocks"] = msg({"type":"document","source":{"type":"content","content":[{"type":"text","text":"first"},img(s)]}}, hi)
C["document pdf"] = msg({"type":"document","title":"Paper","source":{"type":"base64","media_type":"application/pdf","data":b64(b"not a pdf")}}, hi)
C["document url"] = msg({"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}, hi)
C["document file"] = msg({"type":"document","source":{"type":"file","file_id":"file_1"}}, hi)
C["document other source"] = msg({"type":"document","source":{"type":"other"}}, hi)
C["document without a source"] = msg({"type":"document","title":"x"}, hi)
C["web search"] = [{"role":"user","content":"weather?"},{"role":"assistant","content":[
  {"type":"server_tool_use","id":"s1","name":"web_search","input":{"query":"tokyo weather"}},
  {"type":"web_search_tool_result","tool_use_id":"s1","content":[
     {"type":"web_search_result","url":"https://example.com","title":"Weather","encrypted_content":"abc","page_age":"1 day"},
     {"type":"web_search_result","url":"https://example.org","title":"Forecast","snippet":"Sunny all day"}]},
  {"type":"text","text":"It is sunny."}]}]
C["web search error"] = [{"role":"user","content":"weather?"},{"role":"assistant","content":[
  {"type":"web_search_tool_result","tool_use_id":"s1","content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}}]}]
C["web fetch"] = [{"role":"user","content":"read"},{"role":"assistant","content":[
  {"type":"web_fetch_tool_result","tool_use_id":"s1","content":{"type":"web_fetch_result","url":"https://example.com","content":{"type":"document","source":{"type":"text","media_type":"text/plain","data":"page text"}}}}]}]
C["code execution"] = [{"role":"user","content":"run"},{"role":"assistant","content":[
  {"type":"server_tool_use","id":"s1","name":"code_execution","input":{"code":"print(1)"}},
  {"type":"code_execution_tool_result","tool_use_id":"s1","content":{"type":"code_execution_result","stdout":"1\n","stderr":"","return_code":0,"content":[{"type":"code_execution_output","file_id":"f1"}]}}]}]
C["bash code execution"] = [{"role":"user","content":"run"},{"role":"assistant","content":[
  {"type":"bash_code_execution_tool_result","tool_use_id":"s1","content":{"type":"bash_code_execution_result","stdout":"ok","stderr":"warn","return_code":0,"content":[]}}]}]
C["text editor"] = [{"role":"user","content":"edit"},{"role":"assistant","content":[
  {"type":"text_editor_code_execution_tool_result","tool_use_id":"s1","content":{"type":"text_editor_code_execution_str_replace_result","lines":["a","b"],"new_lines":1}},
  {"type":"text_editor_code_execution_tool_result","tool_use_id":"s2","content":{"type":"text_editor_code_execution_tool_result_error","error_code":"unavailable","error_message":"no file"}}]}]
C["encrypted code execution"] = [{"role":"user","content":"run"},{"role":"assistant","content":[
  {"type":"code_execution_tool_result","tool_use_id":"s1","content":{"type":"encrypted_code_execution_result","stderr":"e","content":[],"encrypted_stdout":"zz"}}]}]
C["server result with a text block"] = [{"role":"user","content":"x"},{"role":"assistant","content":[
  {"type":"web_fetch_tool_result","tool_use_id":"s1","content":{"type":"text","text":"nope"}}]}]
C["server result with a tool result"] = [{"role":"user","content":"x"},{"role":"assistant","content":[
  {"type":"mcp_tool_result","tool_use_id":"s1","content":{"type":"tool_result","tool_use_id":"t","content":"inner"}}]}]
C["mcp"] = [{"role":"user","content":"x"},{"role":"assistant","content":[
  {"type":"mcp_tool_use","id":"m1","name":"lookup","server_name":"srv","input":{"q":"a"}},
  {"type":"mcp_tool_result","tool_use_id":"m1","is_error":False,"content":[{"type":"text","text":"found it"}]}]}]
C["tool use with a caller"] = [{"role":"user","content":"x"},{"role":"assistant","content":[
  {"type":"tool_use","id":"t1","name":"get","input":{"a":1.5,"b":True,"c":None,"d":"日本"},"caller":{"type":"code_execution_20250825","tool_id":"s1"}}]}]
C["tool result with an image"] = [{"role":"user","content":"x"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"shot","input":{}}]},
  {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":True,"content":[{"type":"text","text":"here"},img(s)]}]}]
C["tool result with a number"] = [{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":42}]}]
C["tool result with a dict"] = [{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":{"k":"v","n":[1,2]}}]}]
C["search result"] = msg({"type":"search_result","source":"https://example.com","title":"Doc","content":[{"type":"text","text":"result text"}],"citations":{"enabled":True}})
C["tool additions"] = msg({"type":"tool_addition","tool":{"type":"tool_reference","name":"get_weather"}},
  {"type":"tool_removal","tool":{"type":"mcp_tool_reference","server_name":"srv","name":"lookup"}},
  {"type":"tool_addition","tool":{"type":"mcp_toolset_reference","server_name":"srv"}}, hi)
C["tool addition without a name"] = msg({"type":"tool_addition","tool":{"type":"tool_reference"}}, hi)
C["tool reference"] = msg({"type":"tool_reference","tool_name":"get_weather"}, hi)
C["text not a string"] = msg({"type":"text","text":123}, {"type":"text","text":False}, hi)
C["redacted thinking and compaction"] = msg({"type":"redacted_thinking","data":"zz"}, {"type":"compaction","content":"summary of before"}, hi)
C["unknown block"] = msg({"type":"container_upload","file_id":"f"}, hi)
C["url data image"] = msg({"type":"image","source":{"type":"url","url":"data:image/png;base64," + s}}, hi)
C["url not a string"] = msg({"type":"image","source":{"type":"url","url":123}}, hi)
C["url empty"] = msg({"type":"image","source":{"type":"url","url":""}}, hi)
C["document url data image"] = msg({"type":"document","source":{"type":"url","url":"data:image/png;base64," + s}}, hi)
C["document title not a string"] = msg({"type":"document","title":5,"source":{"type":"text","media_type":"text/plain","data":"x"}}, hi)
C["document context a list"] = msg({"type":"document","context":["x"],"source":{"type":"text","media_type":"text/plain","data":"x"}}, hi)
C["document title zero"] = msg({"type":"document","title":0,"source":{"type":"text","media_type":"text/plain","data":"x"}}, hi)
C["document content a dict"] = msg({"type":"document","source":{"type":"content","content":{"hello":1,"world":2}}}, hi)
C["document text data a list"] = msg({"type":"document","source":{"type":"text","media_type":"text/plain","data":[]}}, hi)
C["document text data a dict"] = msg({"type":"document","source":{"type":"text","media_type":"text/plain","data":{}}}, hi)
C["document text data a number"] = msg({"type":"document","source":{"type":"text","media_type":"text/plain","data":5}}, hi)
C["document text data empty"] = msg({"type":"document","source":{"type":"text","media_type":"text/plain","data":""}}, hi)
def fetched(doc): return [{"role":"user","content":"read"},{"role":"assistant","content":[
  {"type":"web_fetch_tool_result","tool_use_id":"s1","content":{"type":"web_fetch_result","url":"https://example.com","content":doc}}]}]
text_src = {"type":"text","media_type":"text/plain","data":"page text"}
C["fetched document without a media type"] = fetched({"type":"document","source":{"type":"text","data":"page text"}})
C["fetched document of html"] = fetched({"type":"document","source":{"type":"text","media_type":"text/html","data":"page text"}})
C["fetched document with a number title"] = fetched({"type":"document","title":5,"source":text_src})
C["fetched document with a title"] = fetched({"type":"document","title":"Page","context":"web","source":text_src,"citations":{"enabled":True},"cache_control":{"type":"ephemeral"}})
C["fetched document with citations yes"] = fetched({"type":"document","source":text_src,"citations":{"enabled":"yes"}})
C["fetched document with citations maybe"] = fetched({"type":"document","source":text_src,"citations":{"enabled":"maybe"}})
C["fetched document with citations null"] = fetched({"type":"document","source":text_src,"citations":None})
C["fetched document with citations empty"] = fetched({"type":"document","source":text_src,"citations":{}})
C["fetched document with a string cache control"] = fetched({"type":"document","source":text_src,"cache_control":"x"})
C["fetched document of a pdf"] = fetched({"type":"document","source":{"type":"base64","media_type":"application/pdf","data":b64(b"not a pdf")}})
C["fetched document of base64 without a media type"] = fetched({"type":"document","source":{"type":"base64","data":b64(b"x")}})
C["fetched document by url"] = fetched({"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}})
C["fetched document by a number url"] = fetched({"type":"document","source":{"type":"url","url":5}})
C["fetched document by file"] = fetched({"type":"document","source":{"type":"file","file_id":"f"}})
C["fetched document of content"] = fetched({"type":"document","source":{"type":"content","content":[{"type":"text","text":"one"},img(s)]}})
C["fetched document of content with thinking"] = fetched({"type":"document","source":{"type":"content","content":[{"type":"thinking","thinking":"x"}]}})
C["fetched document of content with a bad image"] = fetched({"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"base64","data":s}}]}})
C["fetched document of other source"] = fetched({"type":"document","source":{"type":"other"}})
def nest(depth):
    inner = {"type":"web_search_tool_result_error","error_code":"too_many_requests"}
    for _ in range(depth):
        inner = {"type":"web_search_tool_result","content":inner}
    return [{"role":"user","content":"x"},{"role":"assistant","content":[inner]}]
C["server content nested 99 deep"] = nest(99)
C["server content nested 100 deep"] = nest(100)
C["server content nested 101 deep"] = nest(101)
C["image_url string"] = msg({"type":"image_url","image_url":"https://example.com/a.png"}, hi)
C["image_url data string"] = msg({"type":"image_url","image_url":"data:image/png;base64," + s}, hi)
C["image_url low"] = msg({"type":"image_url","image_url":{"url":"data:image/png;base64," + s,"detail":"low"}}, hi)
C["image_url auto"] = msg({"type":"image_url","image_url":{"url":"data:image/png;base64," + s}}, hi)
C["image_url high data"] = msg({"type":"image_url","image_url":{"url":"data:image/png;base64," + s,"detail":"high"}}, hi)
C["image_url bad detail"] = msg({"type":"image_url","image_url":{"url":"https://example.com/a.png","detail":"max"}}, hi)
C["image_url without a url"] = msg({"type":"image_url","image_url":{"detail":"low"}}, hi)
C["image_url empty"] = msg({"type":"image_url","image_url":"  "}, hi)
C["image_url a number"] = msg({"type":"image_url","image_url":5}, hi)
C["image_url missing"] = msg({"type":"image_url"}, hi)
C["file of an image"] = msg({"type":"file","file":{"filename":"chart.png","file_data":"data:image/png;base64," + s}}, hi)
C["file without data"] = msg({"type":"file","file":{"filename":"notes.txt"}}, hi)
C["file of a pdf"] = msg({"type":"file","file":{"file_data":"data:application/pdf;base64," + b64(b"not a pdf")}}, hi)
C["file not a mapping"] = msg({"type":"file","file":"x"}, hi)
C["file with a number name"] = msg({"type":"file","file":{"filename":5,"file_data":"zz"}}, hi)
one_pad = b64(png(800,600) + b"xy")    # ends in one pad
two_pads = b64(png(800,600) + b"x")    # ends in two pads
C["base64 with a pad too many"] = msg(img(one_pad + "="), hi)
C["base64 with a pad too few"] = msg(img(two_pads[:-1]), hi)
C["base64 with one pad"] = msg(img(one_pad), hi)
C["base64 with two pads"] = msg(img(two_pads), hi)
def added(definition, kind="tool_addition"): return msg({"type":kind,"tool":{"type":"tool_definition","definition":definition}}, hi)
city = {"type":"object","properties":{"city":{"type":"string","description":"The city"},"unit":{"type":"string","enum":["c","f"]}},"required":["city"]}
C["tool definition"] = added({"name":"get_weather","description":"Get the weather","input_schema":city})
C["tool definition removed"] = added({"name":"get_weather","description":"Get the weather","input_schema":city}, "tool_removal")
C["tool definition without parameters"] = added({"name":"now","input_schema":{"type":"object"}})
C["tool definition without a schema"] = added({"name":"now","description":"The time"})
C["tool definition without a name"] = added({"description":"The time","input_schema":city})
C["tool definition empty"] = added({})
C["tool definition not a mapping"] = added("now")
C["tool definition missing"] = msg({"type":"tool_addition","tool":{"type":"tool_definition"}}, hi)
C["tool definition of a server tool"] = added({"type":"web_search_20250305","name":"web_search","max_uses":3})
C["tool definition as a function"] = added({"type":"function","function":{"name":"get_weather","description":"Get the weather","parameters":city}})
C["tool definition with parameters"] = added({"type":"function","name":"get_weather","description":"Get the weather","parameters":city,"strict":True})
C["tool definition with an empty schema and parameters"] = added({"name":"get_weather","input_schema":{},"parameters":city})
C["tool definition with function declarations"] = added({"function_declarations":[{"name":"a","parameters":city},"x",{"name":"b","description":"B","parametersJsonSchema":city}]})
C["tool definition with functionDeclarations"] = added({"function_declarations":[],"functionDeclarations":[{"name":"a","parameters":city}]})
C["tool definition with properties of its own"] = added({"name":"f","input_schema":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},"properties":{"b":{"type":"number"},"longer_name":{"type":"boolean"}},"cache_control":{"type":"ephemeral"}})
C["tool definition with own properties and no schema"] = added({"name":"f","properties":{"b":{"type":"number"}}})
C["tool definition of every type"] = added({"name":"every","input_schema":{"type":"object","required":["n","list",5],"properties":{
  "s":{"type":"string"},"n":{"type":"number","description":"A number"},"i":{"type":"integer","enum":[1,2.5,None,True]},"b":{"type":"boolean"},"z":{"type":"null"},
  "list":{"type":"array","items":{"type":"string","enum":["x","y"]}},"lists":{"type":"array","items":{"type":"array","items":{"type":"integer"}}},"bare":{"type":"array"},
  "union":{"type":["string","null"]},"ref":{"$ref":"#/x"},"odd":True,"enumless":{"enum":["a"]},"badenum":{"type":"string","enum":"ab"},
  "nested":{"type":"object","description":"Nested","required":["q"],"properties":{"q":{"type":"string","description":"Two\nlines"},"deep":{"type":"object","properties":{"r":{"type":"integer","description":"Deep"}}},"none":{"type":"object"}}}}}})
C["tool definition with values that are not text"] = added({"name":7,"description":{"b":1,"a":[True,None,"x"]},"input_schema":{"properties":{"p":{"type":"string","description":3.0,"enum":[{"z":1,"y":"it's"}]},"q":{"description":0}},"required":"p"}})
C["tool definition with unmapped values"] = added({"name":"f","description":"","input_schema":"x"})
# longer than the 1024 characters counted at a time: where the text is cut depends on the keys' order
C["tool definition cut by its keys' order"] = added({"name":"long","description":"Search the records of the company","input_schema":{"type":"object","required":["zeta7","alpha3"],"properties":{
  k + str(n): {"type":t,"description":"The " + k + " of record " + str(n*7919) + d} for n in range(12) for k, t, d in
  (("zeta","string",", in Japanese 日本語のテキスト"),("alpha","integer",""),("mid_value","boolean",", antidisestablishmentarianism"))}}})
C["tool definition in japanese"] = added({"name":"天気","description":"都市の天気を調べます。","input_schema":{"type":"object","properties":{"都市":{"type":"string","description":"都市の名前"},"単位":{"type":"string","enum":["摂氏","華氏"]}},"required":["都市"]}})
C["tool definition in a tool result"] = [{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":added({"name":"now","input_schema":city})[0]["content"]}]}]
C["tool use with its keys unsorted"] = [{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get","input":{
  "zip":"100-0001","city":"Tokyo","b":[{"y":1,"x":2}],"a":None,**{f"key{n}": "value " * (n % 5) for n in range(60, 0, -1)}}}]}]
json.dump(C, open(sys.argv[1], "w"), ensure_ascii=False, indent=1)
