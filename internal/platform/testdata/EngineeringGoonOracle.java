import com.huawei.it.roma.liveops.model.extern.appdeploy.deploy.LiveopsDeployFreshRest;
import com.huawei.it.roma.liveops.model.extern.appdeploy.deploy.TemplateDeployInfo;
import com.huawei.it.roma.liveops.model.extern.appdeploy.util.LiveopsUtil;
import com.huawei.it.roma.liveops.model.service.deploy.bean.DeployCallbackBean;
import com.huawei.it.roma.liveops.model.extern.iam.IamTokenRest;
import com.huawei.it.roma.liveops.model.extern.iac.deploy.IacDeployFreshRest;
import com.huawei.it.roma.liveops.model.extern.iac.stack.IacStackProgressRest;
import com.huawei.it.roma.liveops.model.extern.iac.util.IacUtil;
import com.huawei.it.roma.liveops.model.entity.deploy.DeployServiceLogEntity;
import com.huawei.it.roma.liveops.model.mapper.deploy.DeployServiceLogDao;
import com.huawei.it.roma.liveops.model.extern.gaia.GaiaDialTestRest;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceProcessBusiness;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceScheduleBusiness;
import com.huawei.it.roma.liveops.model.service.deploy.util.DialingTestUtil;
import com.alibaba.fastjson.JSON;
import com.alibaba.fastjson.JSONObject;
import com.sun.net.httpserver.HttpServer;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.lang.reflect.Field;
import java.lang.reflect.Proxy;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Map;

public class EngineeringGoonOracle {
    private static void set(Object target, String name, Object value) throws Exception {
        Field field = target.getClass().getDeclaredField(name);
        field.setAccessible(true);
        field.set(target, value);
    }

    private static void check(LiveopsDeployFreshRest reader, String id, boolean group, String status) {
        JSONObject callback = new JSONObject();
        callback.put("appid", "main");
        callback.put("templateType", group ? "groupModel" : "model");
        callback.put(group ? "id" : "jobId", id);
        TemplateDeployInfo outcome = reader.refreshDeploy(DeployCallbackBean.parse(callback.toJSONString()));
        String actual = outcome.getDeployResult().getString("status");
        if (!status.equals(actual)
            || outcome.isFinish() != !"run".equals(status)
            || outcome.isSuccess() != "success".equals(status)) {
            throw new AssertionError(id + ": " + outcome);
        }
        JSONObject line = new JSONObject(true);
        line.put("case", id);
        line.put("status", actual);
        line.put("finish", outcome.isFinish());
        line.put("success", outcome.isSuccess());
        line.put("result", outcome.getDeployResult());
        System.out.println("ORACLE " + line.toJSONString());
    }

    private static void checkIaC(IacDeployFreshRest reader, String id, String expected, int percentage) {
        JSONObject callback = new JSONObject();
        callback.put("id", id);
        callback.put("stackPrevUpdateTime", 100L);
        TemplateDeployInfo outcome = reader.refreshDeploy(DeployCallbackBean.parse(callback.toJSONString()));
        JSONObject result = outcome.getDeployResult();
        if (!expected.equals(result.getString("status")) || result.getIntValue("successPercentage") != percentage) {
            throw new AssertionError(id + ": " + outcome);
        }
        JSONObject line = new JSONObject(true);
        line.put("case", id);
        line.put("status", result.getString("status"));
        line.put("successPercentage", percentage);
        line.put("result", result);
        System.out.println("ORACLE " + line.toJSONString());
    }

    private static void checkStartup(String endpoint, String report, String expected, String finalPhase) throws Exception {
        GaiaDialTestRest gaia = new GaiaDialTestRest();
        set(gaia, "reportDetailUrl", endpoint + "/gaia/{reportId}");
        List<DeployServiceLogEntity> writes = new ArrayList<>();
        DeployServiceLogDao dao = (DeployServiceLogDao) Proxy.newProxyInstance(
            DeployServiceLogDao.class.getClassLoader(), new Class<?>[]{DeployServiceLogDao.class}, (proxy, method, args) -> {
                if (!"update".equals(method.getName())) {
                    throw new AssertionError("unexpected DAO operation " + method);
                }
                writes.add((DeployServiceLogEntity) args[0]);
                return null;
            });
        DialingTestUtil dialing = new DialingTestUtil();
        set(dialing, "gaiaDialTestRest", gaia);
        set(dialing, "deployServiceLogDao", dao);
        DeployServiceProcessBusiness process = new DeployServiceProcessBusiness();
        set(process, "dialingTestUtil", dialing);
        set(process, "deployServiceLogDao", dao);
        DeployServiceScheduleBusiness business = new DeployServiceScheduleBusiness();
        set(business, "deployServiceProcessBusiness", process);
        DeployServiceLogEntity service = new DeployServiceLogEntity();
        service.setId("sample");
        service.setProjectId("synthetic");
        service.setTemplateName("startup");
        service.setStage("start");
        service.setStatus("run");
        service.setDialingTest("{}");
        long now = System.currentTimeMillis();
        service.setStartResult("{\"config\":{\"testType\":\"GAIA\",\"delay\":0,\"interval\":10,\"timeout\":600},"
            + "\"call\":{\"beginTime\":" + now + ",\"loopBeginTime\":" + now + ",\"callTime\":0,\"accrueSuccessPercentage\":0},"
            + "\"result\":{\"jobId\":\"" + report + "\"},\"startSummary\":{\"delay\":0,\"interval\":10,\"timeout\":600,\"runtime\":1}}");
        TemplateDeployInfo outcome = business.goon(service);
        String actual = outcome.getDeployResult().getString("status");
        DeployServiceLogEntity last = writes.get(writes.size() - 1);
        String phase = last.getStage() + "/" + last.getStatus();
        JSONObject startDocument = JSON.parseObject(writes.get(0).getStartResult());
        if (!expected.equals(actual) || !finalPhase.equals(phase) ||
            !report.equals(startDocument.getJSONObject("result").getString("jobId"))) {
            throw new AssertionError(report + ": " + outcome + " " + phase);
        }
        JSONObject line = new JSONObject(true);
        line.put("case", "gaia-" + report);
        line.put("status", actual);
        line.put("phase", phase);
        line.put("observed", startDocument.getString("status"));
        System.out.println("ORACLE " + line.toJSONString());
    }

    public static void main(String[] args) throws Exception {
        HttpServer provider = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        provider.createContext("/status", exchange -> {
            byte[] buffer = new byte[2048];
            ByteArrayOutputStream body = new ByteArrayOutputStream();
            try (InputStream input = exchange.getRequestBody()) {
                int n;
                while ((n = input.read(buffer)) >= 0) {
                    body.write(buffer, 0, n);
                }
            }
            JSONObject request = JSON.parseObject(body.toString("UTF-8"));
            boolean group = request.containsKey("id");
            String id = request.getString(group ? "id" : "jobId");
            boolean valid = "POST".equals(exchange.getRequestMethod())
                && "adapter".equals(exchange.getRequestHeaders().getFirst("appid"))
                && "main".equals(exchange.getRequestHeaders().getFirst("Ops-Appid"))
                && "provider-user".equals(exchange.getRequestHeaders().getFirst("userid"))
                && (group ? "group-key" : "model-key").equals(exchange.getRequestHeaders().getFirst("appKey"))
                && (group ? request.size() == 3 && request.getIntValue("pageNum") == 1 && request.getIntValue("pageSize") == 10 : request.size() == 1);
            if (!valid) {
                exchange.sendResponseHeaders(400, -1);
                exchange.close();
                throw new AssertionError("original request contract changed");
            }
            String status = group ? "unknown-terminal" : id;
            JSONObject response = new JSONObject();
            response.put("code", 200);
            response.put("data", "missing".equals(id) ? new JSONObject[0] : new JSONObject[]{new JSONObject()});
            JSONObject[] rows = (JSONObject[]) response.get("data");
            if (rows.length > 0) {
                rows[0].put(group ? "id" : "jobId", id);
                rows[0].put("status", status);
            }
            byte[] bytes = response.toJSONString().getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json;charset=utf-8");
            exchange.sendResponseHeaders("transport".equals(id) ? 503 : 200, bytes.length);
            exchange.getResponseBody().write(bytes);
            exchange.close();
        });
        provider.createContext("/stack", exchange -> {
            String query = exchange.getRequestURI().getRawQuery();
            if (!"GET".equals(exchange.getRequestMethod()) || !"isolated-token".equals(exchange.getRequestHeaders().getFirst("X-Auth-Token")) || !query.startsWith("detail=true&id=")) {
                exchange.sendResponseHeaders(400, -1);
                exchange.close();
                throw new AssertionError("original IaC status request contract changed");
            }
            String id = query.substring("detail=true&id=".length());
            JSONObject data = new JSONObject();
            data.put("id", id);
            if (!"missing-time".equals(id)) {
                data.put("updateTime", "stale".equals(id) ? 100 : 101);
            }
            data.put("status", "ok".equals(id) || "missing-time".equals(id) || "stale".equals(id) ? "SUCCESS" : "FAILED");
            JSONObject response = new JSONObject();
            response.put("data", data);
            byte[] bytes = response.toJSONString().getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json;charset=utf-8");
            exchange.sendResponseHeaders(200, bytes.length);
            exchange.getResponseBody().write(bytes);
            exchange.close();
        });
        provider.createContext("/progress", exchange -> {
            String query = exchange.getRequestURI().getRawQuery();
            if (!"GET".equals(exchange.getRequestMethod()) || !"isolated-token".equals(exchange.getRequestHeaders().getFirst("X-Auth-Token")) || !query.startsWith("id=")) {
                exchange.sendResponseHeaders(400, -1);
                exchange.close();
                throw new AssertionError("original IaC progress contract changed");
            }
            JSONObject data = new JSONObject();
            data.put("totalNum", 10);
            data.put("SUCCESS", "id=below".equals(query) ? 8 : 9);
            JSONObject response = new JSONObject();
            response.put("data", data);
            byte[] bytes = response.toJSONString().getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json;charset=utf-8");
            exchange.sendResponseHeaders(200, bytes.length);
            exchange.getResponseBody().write(bytes);
            exchange.close();
        });
        provider.createContext("/gaia", exchange -> {
            String id = exchange.getRequestURI().getPath().substring("/gaia/".length());
            if (!"POST".equals(exchange.getRequestMethod())) {
                exchange.sendResponseHeaders(405, -1);
                exchange.close();
                return;
            }
            int status = "outage".equals(id) ? 503 : "missing".equals(id) ? 404 : 200;
            String body = "{\"code\":200,\"data\":{\"state\":\"1\",\"totalNum\":2,\"totalSuccessNum\":"
                + ("failure".equals(id) ? 1 : 2) + "}}";
            if ("invalid".equals(id)) {
                body = "{\"code\":200,\"data\":{\"state\":\"1\"}}";
            }
            if ("absent".equals(id)) {
                body = "{\"code\":200}";
            } else {
                JSONObject response = JSON.parseObject(body);
                JSONObject result = response.getJSONObject("data");
                if ("missing-total".equals(id)) result.remove("totalNum");
                if ("missing-success".equals(id)) result.remove("totalSuccessNum");
                if ("missing-state".equals(id)) result.remove("state");
                if ("invalid-number".equals(id)) result.put("totalNum", "broken");
                body = response.toJSONString();
            }
            byte[] bytes = body.getBytes(StandardCharsets.UTF_8);
            exchange.getResponseHeaders().set("Content-Type", "application/json;charset=utf-8");
            exchange.sendResponseHeaders(status, bytes.length);
            exchange.getResponseBody().write(bytes);
            exchange.close();
        });
        provider.start();
        try {
            LiveopsUtil util = new LiveopsUtil();
            set(util, "appid", "adapter");
            set(util, "userid", "provider-user");
            LiveopsDeployFreshRest reader = new LiveopsDeployFreshRest();
            set(reader, "runtimeUrl", "http://127.0.0.1:" + provider.getAddress().getPort() + "/status");
            set(reader, "refreshModelAppkey", "model-key");
            set(reader, "refreshGroupAppkey", "group-key");
            set(reader, "liveopsUtil", util);
            check(reader, "success", false, "success");
            check(reader, "running", false, "run");
            check(reader, "create", false, "run");
            check(reader, "start", false, "run");
            check(reader, "missing", false, "run");
            check(reader, "group", true, "fail");
            check(reader, "transport", false, "fail");

            String endpoint = "http://127.0.0.1:" + provider.getAddress().getPort();
            IamTokenRest credential = new IamTokenRest() {
                @Override public Map<String, String> getHeaders() {
                    return Collections.singletonMap("X-Auth-Token", "isolated-token");
                }
            };
            IacUtil timeCheck = new IacUtil() {
                @Override public boolean updateTimeCheck() { return true; }
            };
            IacStackProgressRest counter = new IacStackProgressRest();
            set(counter, "iamTokenRest", credential);
            set(counter, "progressUrl", endpoint + "/progress?id=%s");
            IacDeployFreshRest stackReader = new IacDeployFreshRest();
            set(stackReader, "iamTokenRest", credential);
            set(stackReader, "iacUtil", timeCheck);
            set(stackReader, "iacStackProgressRest", counter);
            set(stackReader, "refreshUrl", endpoint + "/stack?detail=true");
            checkIaC(stackReader, "ok", "success", 90);
            checkIaC(stackReader, "stale", "run", 90);
            checkIaC(stackReader, "missing-time", "success", 90);
            checkIaC(stackReader, "threshold", "fail", 90);
            checkIaC(stackReader, "below", "fail", 80);
            checkStartup(endpoint, "outage", "fail", "test/create");
            checkStartup(endpoint, "failure", "run", "start/create");
            checkStartup(endpoint, "success", "success", "test/create");
            checkStartup(endpoint, "missing", "fail", "test/create");
            checkStartup(endpoint, "invalid", "fail", "test/create");
            checkStartup(endpoint, "absent", "fail", "test/create");
            checkStartup(endpoint, "missing-total", "fail", "test/create");
            checkStartup(endpoint, "missing-success", "fail", "test/create");
            checkStartup(endpoint, "missing-state", "fail", "test/create");
            checkStartup(endpoint, "invalid-number", "fail", "test/create");
        } finally {
            provider.stop(0);
        }
    }
}
