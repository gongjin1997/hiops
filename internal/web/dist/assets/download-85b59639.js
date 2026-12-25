function a(t,e,n=""){const c=t instanceof Blob?t:new Blob([t],{type:n}),o=URL.createObjectURL(c);try{const s=document.createElement("a");s.href=o,s.download=e,s.click()}finally{window.setTimeout(()=>URL.revokeObjectURL(o),500)}}function r(t){const e=String(t??""),n=typeof t=="string"&&/^\t|^[\s\u200B-\u200F]*[=+\-@＝＋－＠]/u.test(e)?`'${e}`:e;return/[",\r\n]/.test(n)?`"${n.replace(/"/g,'""')}"`:n}const i=t=>"\uFEFF"+t.map(e=>e.map(r).join(",")).join(`\r
`)+`\r
`,u=(t,e,n)=>a(i([e,...n]),t,"text/csv;charset=utf-8");export{u as a,i as c,a as s};
