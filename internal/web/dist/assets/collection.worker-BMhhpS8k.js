(function(){
/*!
* SHA-256 compression adapted from hash.js 1.1.7 (lib/hash/sha/256.js and common.js).
* Fixed-size word buffers and the full 64-bit bit-length field for files beyond 512 MiB.
* This software is licensed under the MIT License.
*
* Copyright Fedor Indutny, 2014.
*
* Permission is hereby granted, free of charge, to any person obtaining a
* copy of this software and associated documentation files (the
* "Software"), to deal in the Software without restriction, including
* without limitation the rights to use, copy, modify, merge, publish,
* distribute, sublicense, and/or sell copies of the Software, and to permit
* persons to whom the Software is furnished to do so, subject to the
* following conditions:
*
* The above copyright notice and this permission notice shall be included
* in all copies or substantial portions of the Software.
*
* THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
* OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
* MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN
* NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM,
* DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR
* OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE
* USE OR OTHER DEALINGS IN THE SOFTWARE.
*/
let e=1048576,t=new Uint32Array([0x428a2f98,0x71374491,0xb5c0fbcf,0xe9b5dba5,961987163,0x59f111f1,0x923f82a4,0xab1c5ed5,0xd807aa98,310598401,607225278,0x550c7dc3,0x72be5d74,0x80deb1fe,0x9bdc06a7,0xc19bf174,0xe49b69c1,0xefbe4786,0xfc19dc6,604807628,770255983,0x4a7484aa,0x5cb0a9dc,0x76f988da,0x983e5152,0xa831c66d,0xb00327c8,0xbf597fc7,0xc6e00bf3,0xd5a79147,0x6ca6351,338241895,666307205,773529912,0x4d2c6dfc,0x53380d13,0x650a7354,0x766a0abb,0x81c2c92e,0x92722c85,0xa2bfe8a1,0xa81a664b,0xc24b8b70,0xc76c51a3,0xd192e819,0xd6990624,0xf40e3585,275423344,430227734,506948616,659060556,883997877,958139571,0x4ed8aa4a,0x5b9cca4f,0x682e6ff3,0x748f82ee,0x78a5636f,0x84c87814,0x8cc70208,0x90befffa,0xa4506ceb,0xbef9a3f7,0xc67178f2]),n=(e,t)=>e>>>t|e<<32-t;function r(e,r,i,a){for(let e=0;e<16;e++)r[e]=i.getUint32(a+e*4);for(let e=16;e<64;e++){let t=r[e-15],i=r[e-2],a=n(t,7)^n(t,18)^t>>>3,o=n(i,17)^n(i,19)^i>>>10;r[e]=r[e-16]+a+r[e-7]+o}let o=e[0],s=e[1],c=e[2],l=e[3],u=e[4],d=e[5],f=e[6],p=e[7];for(let e=0;e<64;e++){let i=n(u,6)^n(u,11)^n(u,25),a=n(o,2)^n(o,13)^n(o,22),m=p+i+(u&d^~u&f)+t[e]+r[e]|0,h=a+(o&s^o&c^s&c)|0;p=f,f=d,d=u,u=l+m|0,l=c,c=s,s=o,o=m+h|0}e[0]+=o,e[1]+=s,e[2]+=c,e[3]+=l,e[4]+=u,e[5]+=d,e[6]+=f,e[7]+=p}async function*i(t){let n=t.stream().getReader({mode:`byob`}),r=new ArrayBuffer(e);try{for(let i=0;i<t.size;i+=e){let a=Math.min(e,t.size-i),o=0;for(;o<a;){let{done:e,value:t}=await n.read(new Uint8Array(r,o,a-o));if(e||!t.byteLength||t.byteOffset!==o)throw Error(`Incomplete slice`);r=t.buffer,o+=t.byteLength}yield new DataView(r,0,a)}}finally{await n.cancel(),n.releaseLock()}}async function a(e,t){let n=new Uint32Array([0x6a09e667,0xbb67ae85,0x3c6ef372,0xa54ff53a,0x510e527f,0x9b05688c,528734635,0x5be0cd19]),a=/* @__PURE__ */ new Uint32Array(64),o=e.size%64,s=new Uint8Array(o<56?64:128),c=0;for await(let o of i(e)){let e=0;for(;e+64<=o.byteLength;e+=64)r(n,a,o,e);e<o.byteLength&&s.set(new Uint8Array(o.buffer,e,o.byteLength-e)),c+=o.byteLength,t(c)}s[o]=128;let l=new DataView(s.buffer);l.setUint32(s.length-8,Math.floor(e.size/536870912)),l.setUint32(s.length-4,e.size*8>>>0);for(let e=0;e<s.length;e+=64)r(n,a,l,e);return Array.from(n,e=>e.toString(16).padStart(8,`0`)).join(``)}self.onmessage=async({data:e})=>{let t=0;try{let n=await a(e,e=>{e-t>=8388608&&(self.postMessage({bytes:e}),t=e)});self.postMessage({digest:n,bytes:e.size})}catch{self.postMessage({failed:!0})}}})();