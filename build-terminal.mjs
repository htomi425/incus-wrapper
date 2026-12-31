// xterm 6 creates style elements at runtime. Give those elements the
// terminal page's style nonce without relaxing CSP for any inline script.
import {readFile, writeFile, mkdir, copyFile} from "node:fs/promises";

const out = "cmd/incus-wrapper/vendor/";
const base = "node_modules/@xterm/";
await mkdir(out, {recursive: true});
const source = await readFile(base + "xterm/lib/xterm.js", "utf8");
const style = /[\w$]+(?:\.[\w$]+)*\.createElement\("style"\)/g;
if (source.match(style)?.length !== 4) throw new Error("Review xterm style creation before updating");
const adapted = source.replace(style, "Object.assign($&,{nonce:styleNonce})");
await writeFile(out + "xterm.js", "((styleNonce)=>{\n" + adapted + "\n})(document.currentScript.nonce);\n");
await copyFile(base + "addon-fit/lib/addon-fit.js", out + "addon-fit.js");
await copyFile(base + "xterm/css/xterm.css", out + "xterm.css");
for (const name of ["xterm", "addon-fit"]) {
  await copyFile(base + name + "/LICENSE", out + name + ".txt");
}
