package webui

import (
	"bytes"
	"errors"
)

type riskChunkReplacement struct {
	target, replacement string
}

// Enable local operation risk verification on the published basic-operations
// forms instead of skipping approval because the release bundle hardcodes HCS.
func foundationRiskEntry(kind string) func([]byte) ([]byte, error) {
	return func(data []byte) ([]byte, error) {
		var replacements []riskChunkReplacement
		switch kind {
		case "sendFile":
			replacements = []riskChunkReplacement{
				{
					target:      `if("HCS"!==m["versionType"]){var a=Object(p["a"])()||"",r=new f.a.OperationRiskControl,o=k();r.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:a,operatObjStr:a,objectIdList:[a],serviceId:o,operator:O,tenantId:j},initApi:h,reqHeaders:w,checkFlowNumberApi:b,updateDialog:function(e,a,r,o){var i=r.type;if("function"===typeof t){var c=Object(u["a"])(Object(u["a"])({},e),o);"submit"!==i&&"escape"!==i||t(n,c)}}})}else"function"===typeof t&&t(n,{processNo:"0",ruleId:"0"})`,
					replacement: `{var a=(window.hicHelper&&window.hicHelper.appId)||Object(p["a"])()||document.documentElement.dataset.liveopsEnvironment||"",r=new f.a.OperationRiskControl,o=k();r.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:a,operatObjStr:a,objectIdList:[a],serviceId:o,operator:O,tenantId:j},initApi:h,reqHeaders:Object(v["b"])(),checkFlowNumberApi:b,updateDialog:function(e,a,r,o){var i=r.type;if("function"===typeof t){var c=Object(u["a"])(Object(u["a"])({},e),o);"submit"!==i&&"escape"!==i||t(n,c)}}})}`,
				},
				{
					target:      `var o=t.attributes,c=o.dataObject.batchCheckInfo;this.__initFormData(o),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(c),this.__display(),this.__show(r),this.__showRequiredLabel()`,
					replacement: `var o=t.attributes,c=o.dataObject.batchCheckInfo;this.localRiskOrders=Array.isArray(t.orders)?t.orders:[],this.__initFormData(o),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(c),this.__display(),this.__show(r),this.__showRequiredLabel(),1===this.operateRuleList.length&&(this.orcSelectList&&this.orcSelectList.querySelector(".orc-input-wrap")&&-1===this.orcSelectList.querySelector(".orc-input-wrap").className.indexOf(" has-value")&&(this.orcSelectList.querySelector(".orc-input-wrap").className+=" has-value"),this.__setValue(this.operateRuleList[0]))`,
				},
				{
					target:      `{key:"getProcessNoData",value:function(){var e=window.localStorage.getItem("orcProcessNo"),t=e?JSON.parse(e):{},n=this.__getProcessType(),a=t[n]||"";this.processNoArr=a?[{value:a,name:""}]:[]}}`,
					replacement: `{key:"getProcessNoData",value:function(){for(var e=[],t=Array.isArray(this.localRiskOrders)?this.localRiskOrders:[],n=0;n<t.length;n+=1){var a=t[n];a&&a.processNumber&&String(a.ruleId)===String(this.createData.ruleId)&&e.push({value:String(a.processNumber),name:""})}this.processNoArr=e}}`,
				},
				{
					target:      `else if(e&&e.response){var r=e.response.data.errors,o=r[0].detail;t.__renderFailedIcon(".process-validate",o)}`,
					replacement: `else if(e&&e.response){var r=e.response.data&&e.response.data.errors,o=(r&&r[0]&&r[0].detail)||(e.response.data&&e.response.data.meta&&e.response.data.meta.cause)||"\u6821\u9a8c\u5931\u8d25";t.__renderFailedIcon(".process-validate",o)}`,
				},
				{
					target:      `Object(b["d"])(g).then((function(e){"200"===e.code?`,
					replacement: `Object(b["d"])(g).then((function(e){"200"===(null===e||void 0===e?void 0:e.code)?`,
				},
			}
		case "order":
			replacements = []riskChunkReplacement{
				{
					target:      `if("HCS"!==g["versionType"]){var i=Object(f["a"])()||"",r=new d.a.OperationRiskControl,o=C();r.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:i,operatObjStr:i,objectIdList:[i],serviceId:o,operator:y,tenantId:x},initApi:m,reqHeaders:k,checkFlowNumberApi:v,updateDialog:function(e,i,r,o){var s=r.type;if("function"===typeof t){var a=Object(h["a"])(Object(h["a"])({},e),o);"submit"!==s&&"escape"!==s||t(n,a)}}})}else"function"===typeof t&&t(n,{processNo:"0",ruleId:"0"})`,
					replacement: `{var i=(window.hicHelper&&window.hicHelper.appId)||Object(f["a"])()||document.documentElement.dataset.liveopsEnvironment||"",r=new d.a.OperationRiskControl,o=C();r.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:i,operatObjStr:i,objectIdList:[i],serviceId:o,operator:y,tenantId:x},initApi:m,reqHeaders:Object(p["b"])(),checkFlowNumberApi:v,updateDialog:function(e,i,r,o){var s=r.type;if("function"===typeof t){var a=Object(h["a"])(Object(h["a"])({},e),o);"submit"!==s&&"escape"!==s||t(n,a)}}})}`,
				},
				{
					target:      `var o=t.attributes,a=o.dataObject.batchCheckInfo;this.__initFormData(o),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(a),this.__display(),this.__show(r),this.__showRequiredLabel()`,
					replacement: `var o=t.attributes,a=o.dataObject.batchCheckInfo;this.localRiskOrders=Array.isArray(t.orders)?t.orders:[],this.__initFormData(o),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(a),this.__display(),this.__show(r),this.__showRequiredLabel(),1===this.operateRuleList.length&&(this.orcSelectList&&this.orcSelectList.querySelector(".orc-input-wrap")&&-1===this.orcSelectList.querySelector(".orc-input-wrap").className.indexOf(" has-value")&&(this.orcSelectList.querySelector(".orc-input-wrap").className+=" has-value"),this.__setValue(this.operateRuleList[0]))`,
				},
				{
					target:      `{key:"getProcessNoData",value:function(){var e=window.localStorage.getItem("orcProcessNo"),t=e?JSON.parse(e):{},n=this.__getProcessType(),i=t[n]||"";this.processNoArr=i?[{value:i,name:""}]:[]}}`,
					replacement: `{key:"getProcessNoData",value:function(){for(var e=[],t=Array.isArray(this.localRiskOrders)?this.localRiskOrders:[],n=0;n<t.length;n+=1){var i=t[n];i&&i.processNumber&&String(i.ruleId)===String(this.createData.ruleId)&&e.push({value:String(i.processNumber),name:""})}this.processNoArr=e}}`,
				},
				{
					target:      `else if(e&&e.response){var r=e.response.data.errors,o=r[0].detail;t.__renderFailedIcon(".process-validate",o)}`,
					replacement: `else if(e&&e.response){var r=e.response.data&&e.response.data.errors,o=(r&&r[0]&&r[0].detail)||(e.response.data&&e.response.data.meta&&e.response.data.meta.cause)||"\u6821\u9a8c\u5931\u8d25";t.__renderFailedIcon(".process-validate",o)}`,
				},
			}
		case "downloadFile":
			replacements = []riskChunkReplacement{
				{
					target:      `if("HCS"!==m["versionType"]){var a=Object(f["a"])()||"",i=new p.a.OperationRiskControl,r=j();i.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:a,operatObjStr:a,objectIdList:[a],serviceId:r,operator:k,tenantId:x},initApi:v,reqHeaders:O,checkFlowNumberApi:b,updateDialog:function(e,a,i,r){var o=i.type;if("function"===typeof t){var c=Object(u["a"])(Object(u["a"])({},e),r);"submit"!==o&&"escape"!==o||t(n,c)}}})}else"function"===typeof t&&t(n,{processNo:"0",ruleId:"0"})`,
					replacement: `{var a=(window.hicHelper&&window.hicHelper.appId)||Object(f["a"])()||document.documentElement.dataset.liveopsEnvironment||"",i=new p.a.OperationRiskControl,r=j();i.init({poperationVerificaData:{step:"",invokingMethod:e,projectId:a,operatObjStr:a,objectIdList:[a],serviceId:r,operator:k,tenantId:x},initApi:v,reqHeaders:Object(h["b"])(),checkFlowNumberApi:b,updateDialog:function(e,a,i,r){var o=i.type;if("function"===typeof t){var c=Object(u["a"])(Object(u["a"])({},e),r);"submit"!==o&&"escape"!==o||t(n,c)}}})}`,
				},
				{
					target:      `var r=t.attributes,c=r.dataObject.batchCheckInfo;this.__initFormData(r),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(c),this.__display(),this.__show(i),this.__showRequiredLabel()`,
					replacement: `var r=t.attributes,c=r.dataObject.batchCheckInfo;this.localRiskOrders=Array.isArray(t.orders)?t.orders:[],this.__initFormData(r),this.__isPassFun(),this.__renderBody(),this.handlerBatchInfo(c),this.__display(),this.__show(i),this.__showRequiredLabel(),1===this.operateRuleList.length&&(this.orcSelectList&&this.orcSelectList.querySelector(".orc-input-wrap")&&-1===this.orcSelectList.querySelector(".orc-input-wrap").className.indexOf(" has-value")&&(this.orcSelectList.querySelector(".orc-input-wrap").className+=" has-value"),this.__setValue(this.operateRuleList[0]))`,
				},
				{
					target:      `{key:"getProcessNoData",value:function(){var e=window.localStorage.getItem("orcProcessNo"),t=e?JSON.parse(e):{},n=this.__getProcessType(),a=t[n]||"";this.processNoArr=a?[{value:a,name:""}]:[]}}`,
					replacement: `{key:"getProcessNoData",value:function(){for(var e=[],t=Array.isArray(this.localRiskOrders)?this.localRiskOrders:[],n=0;n<t.length;n+=1){var a=t[n];a&&a.processNumber&&String(a.ruleId)===String(this.createData.ruleId)&&e.push({value:String(a.processNumber),name:""})}this.processNoArr=e}}`,
				},
				{
					target:      `else if(e&&e.response){var i=e.response.data.errors,r=i[0].detail;t.__renderFailedIcon(".process-validate",r)}`,
					replacement: `else if(e&&e.response){var i=e.response.data&&e.response.data.errors,r=(i&&i[0]&&i[0].detail)||(e.response.data&&e.response.data.meta&&e.response.data.meta.cause)||"\u6821\u9a8c\u5931\u8d25";t.__renderFailedIcon(".process-validate",r)}`,
				},
			}
		default:
			return nil, errors.New("未知的基础运维风控页面")
		}
		replacements = append(replacements,
			riskChunkReplacement{
				target:      `{key:"confirmClick",value:function(){this.__submit()}}`,
				replacement: `{key:"confirmClick",value:function(){this.disabled||this.__submit()}}`,
			},
			riskChunkReplacement{
				target:      `t&&t.attributes&&attributes.registryVO&&attributes.registryVO.value?JSON.parse(attributes.registryVO.value):[]`,
				replacement: `t&&t.attributes&&t.attributes.registryVO&&t.attributes.registryVO.value?JSON.parse(t.attributes.registryVO.value):[]`,
			},
			riskChunkReplacement{
				target:      `value:e.ruleId||"",ruleId:e.ruleId||""`,
				replacement: `value:null!=e.ruleId?String(e.ruleId):"",ruleId:null!=e.ruleId?String(e.ruleId):""`,
			},
		)
		out := data
		for _, item := range replacements {
			if bytes.Count(out, []byte(item.target)) != 1 {
				return nil, errors.New("基础运维本地风控入口不匹配: " + kind)
			}
			out = bytes.Replace(out, []byte(item.target), []byte(item.replacement), 1)
		}
		return out, nil
	}
}
