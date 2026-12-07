import com.alibaba.fastjson.JSON;
import com.alibaba.fastjson.JSONArray;
import com.alibaba.fastjson.JSONObject;
import com.huawei.it.roma.liveops.model.entity.deploy.DeployProjectEntity;
import com.huawei.it.roma.liveops.model.extern.appdeploy.bean.ParamValidateResult;
import com.huawei.it.roma.liveops.model.extern.appdeploy.template.AppGroupRest;
import com.huawei.it.roma.liveops.model.extern.appdeploy.template.AppModelRest;
import com.huawei.it.roma.liveops.model.extern.appdeploy.util.LiveopsUtil;
import com.huawei.it.roma.liveops.model.extern.appdeploy.util.LiveopsValidateUtil;
import com.huawei.it.roma.liveops.model.extern.csb.CsbGlobalParam;
import com.huawei.it.roma.liveops.model.extern.csb.CsbGlobalParamRest;
import com.huawei.it.roma.liveops.model.extern.iac.bean.IacValidateResultBean;
import com.huawei.it.roma.liveops.model.extern.iac.deploy.IacDeployStartRest;
import com.huawei.it.roma.liveops.model.extern.iac.template.IacTemplateQueryRest;
import com.huawei.it.roma.liveops.model.extern.iac.util.IacUtil;
import com.huawei.it.roma.liveops.model.extern.iam.IamTokenRest;
import com.huawei.it.roma.liveops.model.service.deploy.bean.DeployParameterBean;
import com.huawei.it.roma.liveops.model.service.deploy.util.DeployParameterUtil;
import com.sun.net.httpserver.HttpServer;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

public class EngineeringTemplateGrammarOracle {
    private static void attach(Object target, String field, Object value) throws Exception {
        Field f = target.getClass().getDeclaredField(field);
        f.setAccessible(true);
        f.set(target, value);
    }

    private static void require(boolean value, String label) {
        if (!value) throw new AssertionError(label);
    }

    private static void emit(String label, JSONObject result) {
        JSONObject report = new JSONObject();
        report.put("case", label);
        report.put("result", result);
        System.out.println("ORACLE " + report.toJSONString());
    }

    private static void liveOpsOracle() throws Exception {
        LiveopsValidateUtil validator = new LiveopsValidateUtil();
        attach(validator, "liveopsUtil", new LiveopsUtil());
        attach(validator, "deployParameterUtil", new DeployParameterUtil() {
            @Override public JSONArray getGlobalParameters(String app) {
                require("main".equals(app), "application scope");
                return JSON.parseArray("[{\"name\":\"some.arg\",\"value\":\"global\"},{\"name\":\"blank-value\",\"value\":\" null \"}]");
            }
        });
        attach(validator, "appModelRest", new AppModelRest() {
            @Override public JSONObject queryAppModel(com.huawei.it.roma.liveops.model.extern.appdeploy.template.AppModelQueryVO query) {
                require("main".equals(query.getAppId()) && "app".equals(query.getAmType()), "template query scope");
                String plus = "model-warn".equals(query.getAmId()) ? ",{\"name\":\"blank_value\"}" : "";
                return JSON.parseObject("{\"code\":\"200\",\"data\":[{\"stepParams\":[{\"name\":\"some_arg\"}" + plus + "]}]}");
            }
        });
        attach(validator, "appGroupRest", new AppGroupRest() {
            @Override public JSONObject queryGroup(String app, String id) {
                require("main".equals(app), "group query scope");
                String key = "group-missing".equals(id) ? "missing" : "some_arg";
                return JSON.parseObject("{\"code\":\"200\",\"data\":[{\"stepParams\":[{\"name\":\"" + key + "\"}]}]}");
            }
        });
        DeployParameterBean inputs = new DeployParameterBean();
        inputs.setAppid("main");
        inputs.setServiceConfig(JSON.parseArray("[{\"name\":\"some-arg\",\"value\":\"service\"}]"));
        for (String label : Arrays.asList("model-valid", "model-warn", "group-valid", "group-missing")) {
            inputs.setTemplateType(label.startsWith("group") ? "GroupMODEL" : "model");
            inputs.setId(label);
            ParamValidateResult result = validator.validate(inputs);
            require(result.ifError() == "group-missing".equals(label), "app/group missing");
            require(result.ifWarn() == "model-warn".equals(label), "app/group warning");
            if (!result.ifError()) require("global".equals(result.getNormalMap().get("some_arg")), "global wins normalized app key");
            emit(label, result.toJSONObject());
        }
    }

    public static void main(String[] args) throws Exception {
        liveOpsOracle();
        final AtomicInteger grammar = new AtomicInteger();
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/rest/v1/stack/grammarcheck", request -> {
            if (!"POST".equals(request.getRequestMethod()) || !"local-only".equals(request.getRequestHeaders().getFirst("X-Auth-Token"))) {
                request.sendResponseHeaders(403, -1);
                request.close();
                return;
            }
            ByteArrayOutputStream buffer = new ByteArrayOutputStream();
            try (InputStream input = request.getRequestBody()) {
                byte[] block = new byte[1024];
                for (int n; (n = input.read(block)) >= 0;) buffer.write(block, 0, n);
            }
            JSONObject model = JSON.parseObject(buffer.toString("UTF-8"));
            JSONObject data = model.getJSONObject("spec").getJSONObject("data");
            require("service".equals(data.getJSONObject("shared").getString("value")), "mapped service input");
            require("string".equals(data.getJSONObject("inserted").getString("type")), "inserted parameter schema");
            int called = grammar.incrementAndGet();
            byte[] reply = (called == 1 ? "{\"success\":\"true\",\"code\":\"accepted\"}" : "{\"success\":false,\"code\":\"rejected\"}")
                .getBytes(StandardCharsets.UTF_8);
            request.getResponseHeaders().set("Content-Type", "application/json");
            request.sendResponseHeaders(200, reply.length);
            request.getResponseBody().write(reply);
            request.close();
        });
        server.start();
        try {
            IacDeployStartRest service = new IacDeployStartRest();
            attach(service, "templateQueryRest", new IacTemplateQueryRest() {
                @Override public JSONObject queryTemplateDetail(String id, String version) {
                    require("fixture".equals(id) && "one".equals(version), "template identity");
                    return JSON.parseObject("{\"metadata\":{\"name\":\"fixture\"},\"spec\":{\"data\":{\"shared\":{\"type\":\"string\",\"value\":\"template\"},"
                        + "\"arr\":{\"value\":[1,2]},\"literal\":{\"value\":\"null\"},\"space\":{\"value\":\" \"}},"
                        + "\"reference\":\"${shared} ${global} ${blank} ${arr} ${literal} ${space} ${inserted} ${missing} ${steps::output}\"}}");
                }
            });
            attach(service, "csbGlobalParamRest", new CsbGlobalParamRest() {
                @Override public List<CsbGlobalParam> list(String key, String scope, Boolean decrypt) {
                    require("globals".equals(scope) && Boolean.TRUE.equals(decrypt), "global parameter contract");
                    return Arrays.asList(new CsbGlobalParam().setKey("shared").setValue("global-loses"),
                        new CsbGlobalParam().setKey("global").setValue("from-global"), new CsbGlobalParam().setKey("blank").setValue(""));
                }
            });
            attach(service, "globalAppid", "globals");
            attach(service, "iamTokenRest", new IamTokenRest() {
                @Override public Map<String,String> getHeaders() { return Collections.singletonMap("X-Auth-Token", "local-only"); }
            });
            attach(service, "validateUrl", "http://127.0.0.1:" + server.getAddress().getPort() + "/rest/v1/stack/grammarcheck");
            DeployParameterBean params = new DeployParameterBean();
            params.setId("fixture"); params.setAppid("main"); params.setTemplateName("fixture"); params.setVersion("one");
            params.setServiceConfig(JSON.parseArray("[{\"name\":\"shared\",\"value\":\"service\"},{\"name\":\"inserted\",\"value\":\"extra\"}]"));
            DeployProjectEntity project = new DeployProjectEntity();
            for (String type : Arrays.asList("deploy", "upgrade", "scaleOut")) {
                project.setType(type);
                IacValidateResultBean result = service.validate(project, params);
                ParamValidateResult check = result.getParameterCheckResult();
                require(check.getMissingList().equals(Collections.singletonList("missing")), "only unqualified missing parameter");
                require("service".equals(check.getNormalMap().get("shared")), "service takes precedence");
                require("[1,2]".equals(check.getNormalMap().get("arr")), "array format");
                require("null".equals(check.getNormalMap().get("literal")), "literal null");
                require(check.getWarnMap().containsKey("blank"), "empty warning");
                require(("deploy".equals(type)) == (result.getGrammarCheckResult() == null), "grammar project type");
                if ("upgrade".equals(type)) require(new IacUtil().checkSuccess(result.getGrammarCheckResult()), "string true success");
                if ("scaleOut".equals(type)) require(!new IacUtil().checkSuccess(result.getGrammarCheckResult()), "explicit rejection");
                emit(type, result.toJSONObject());
            }
            require(grammar.get() == 2, "grammar request count");
        } finally {
            server.stop(0);
        }
    }
}
