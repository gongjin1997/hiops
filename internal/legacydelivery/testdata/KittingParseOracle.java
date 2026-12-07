import com.alibaba.fastjson.JSON;
import com.alibaba.fastjson.JSONObject;
import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;
import java.net.URLDecoder;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.lang.reflect.*;
import java.nio.file.*;
import java.util.*;
import java.util.concurrent.Executor;

public final class KittingParseOracle {
    private static final String MODEL = "com.huawei.it.roma.liveops.model.";
    private static final String FOUNDATION = "com.huawei.it.roma.liveops.app.";

    public static void main(String[] args) throws Exception {
        Path root = Paths.get(args[1]).toAbsolutePath();
        Files.createDirectories(root);
        Map<String,JSONObject> objects = new java.util.concurrent.ConcurrentHashMap<>();
        Map<String,String> settings = new java.util.concurrent.ConcurrentHashMap<>();
        Set<String> listing = Collections.synchronizedSet(new LinkedHashSet<>());
        HttpServer service = HttpServer.create(new InetSocketAddress("127.0.0.1",0),0);
        service.createContext("/", exchange -> {
            String key = exchange.getRequestURI().getPath();
            Map<String,String> query = query(exchange.getRequestURI().getRawQuery());
            if ("/csb".equals(key)) {
                if (!"config-fixture".equals(exchange.getRequestHeaders().getFirst("X-Oracle")) ||
                    !"oracle-app".equals(query.get("extAppids")) || !"true".equals(query.get("decrypt"))) {
                    respond(exchange,400,"text/plain","wrong CSB fixture identity");
                    return;
                }
                String name = query.get("key"), value = settings.get(name);
                JSONObject row = new JSONObject();
                row.put("key",name);
                row.put("appid","oracle-app");
                row.put("value",value);
                respond(exchange,200,"application/json",JSON.toJSONString(Collections.singletonMap("data",
                    value == null ? Collections.emptyList() : Collections.singletonList(row))));
                return;
            }
            if ("2".equals(query.get("list-type")) && "/".equals(query.get("delimiter"))) {
                String prefix = query.get("prefix"), continuation = query.get("continuation-token");
                String step = prefix + "|" + (continuation == null ? "" : continuation);
                listing.add(step);
                respond(exchange,200,"application/xml",listObjects(prefix,continuation));
                return;
            }
            JSONObject object = objects.get(key);
            respond(exchange,object == null ? 404 : 200,"application/json",object == null ? "" : JSON.toJSONString(object));
        });
        service.start();
        String endpoint = "http://127.0.0.1:"+service.getAddress().getPort();
        settings.put("envConfig_cachePath",root.resolve("cache").toString()+"/");
        settings.put("envConfig_sourceDirPath",root.toString());
        settings.put("envConfig_targetDirPath",root.resolve("target").toString());
        settings.put("envConfig_sourceBucket","source");
        settings.put("envConfig_targetBucket","target");
        settings.put("envConfig_ruleSetId","rules");
        settings.put("envConfig_imageRepo","registry.example.test");
        settings.put("envConfig_imageOrga","project");
        settings.put("Global.obs-endpoint",endpoint);
        settings.put("Global.hcs-ak","oracle-public-id");
        settings.put("Global.hcs-sk","oracle-secret");
        try {
        if ("foundation".equals(args[0])) {
            objects.put("/source/source-prefix/1.0/example/reduce/target/build.json",JSON.parseObject("{\"sources\":[],\"ignoreds\":[]}"));
            foundation("inline-normal", root, false, endpoint, false);
            foundation("foundation-custom", root, false, endpoint, false);
            foundation("foundation-custom-bad-rule", root, false, endpoint, false);
            foundation("foundation-duplicate", root, false, endpoint, false);
            foundation("foundation-serial", root, false, endpoint, false);
            foundation("foundation-subkit", root, false, endpoint, false);
            objects.put("/source/source-prefix/1.0/example/build.json",subkitBuild());
            foundation("foundation-subkit-slim-unruled", root, true, endpoint, false);
            foundation("foundation-subkit-slim", root, true, endpoint, false);
            foundation("inline-slim", root, true, endpoint, false);
            objects.put("/source/incoming/package.json",classic(false));
            foundation("foundation-obs", root, false, endpoint, true);
            objects.clear();
            foundation("inline-slim-missing-build", root, true, endpoint, false);
        } else {
            model("classic", root, "1.0/example/package.json", classic(false), Arrays.asList("api"), "", endpoint);
            objects.put("/source/1.0/example/package.json",classic(false));
            model("model-obs", root, "1.0/example/package.json", classic(false), Arrays.asList("api"), endpoint, endpoint);
            model("classic-slim", root, "1.0/example/package.json", classic(true), Arrays.asList("api"), "", endpoint);
            write(root,"1.0/example/build.json",subkitBuild());
            model("model-subkit",root,"1.0/example/package.json",subkit(false),Arrays.asList("api"),"",endpoint);
            model("model-subkit-slim",root,"1.0/example/package.json",subkit(true),Arrays.asList("api"),"",endpoint);
            JSONObject leaf = JSON.parseObject("{\"KittingID\":\"leaf\",\"KittingName\":\"工程叶\",\"Version\":\"4.0\",\"Description\":\"叶说明\",\"Type\":\"Ignored\",\n                 \"Artifacts\":[{\"id\":\"api\",\"Type\":\"package\",\"path\":\"bundle/modules/api.zip\",\"version\":\"7\",\"microservice_name\":\"api\",\n                 \"name\":\"display\",\"tag_info\":\"Bundle_NZ\",\"checksum\":\"known\",\"signature_filepath\":\"sign/api.sig\",\"module_name\":\"module\",\"isOnline\":true}]}");
            model("heam-service", root, "1.0/heam/package.json", leaf, Arrays.asList("api"), "", endpoint);
            write(root, "1.0/heam/child/package.json", leaf);
            for (String kind : Arrays.asList("Product", "Solution")) {
                JSONObject tree = JSON.parseObject("{\"KittingID\":\"parent\",\"KittingName\":\"工程树\",\"Version\":\"5.0\",\"Description\":\"树说明\",\n                     \"Product\":[{\"path\":\"tree/child.zip\"}]}");
                tree.put("Type", kind);
                model("heam-" + kind.toLowerCase(Locale.ROOT), root, "1.0/heam/package.json", tree, Arrays.asList("api"), "", endpoint);
            }
            String partitionKey = "1.0/heam-baseline/package.json";
            JSONObject partition = JSON.parseObject("{\"KittingID\":\"partition\",\"KittingName\":\"分区\",\"Version\":\"8\",\"Artifacts\":[{\"Type\":\"docker-image\",\"path\":\"body/images/core.tar\",\"version\":\"4\",\"microservice_name\":\"api\",\"name\":\"core\",\"image_type\":\"partition\",\"base_image_name\":\"runtime\",\"base_image_version\":\"2\"}]}");
            objects.put("/source/" + partitionKey,partition);
            String base = "{\"KittingID\":\"bases\",\"Artifacts\":[{\"id\":\"base\",\"Type\":\"baseimage\",\"path\":\"body/oci/runtime.tar\",\"name\":\"runtime\",\"version\":\"2\",\"tag_info\":\"ignored\"},{\"Type\":\"package\",\"path\":\"body/ignored.txt\",\"name\":\"ignored\"}]}";
            objects.put("/source/1.0/heam-baseline/a-base/package.json",JSON.parseObject(base));
            model("heam-obs-bases",root,partitionKey,partition,Arrays.asList("api"),endpoint,endpoint);
            if (listing.size() != 5 || !listing.contains("1.0/heam-baseline/|page-2")) throw new AssertionError("OBS paging evidence: " + listing);
            model("heam-obs-filtered",root,partitionKey,partition,Arrays.asList("other"),endpoint,endpoint);
            JSONObject custom = JSON.parseObject("{\"id\":\"custom\",\"name\":\"example\",\"version\":\"9\",\"artifactory\":[{\"type\":\"docker-image\",\"path\":\"/api/7/api.tar\",\"directory\":\"/release/\",\"pathname\":\"fixtures/api:7\",\"tag_info\":\"Bundle&NZ\",\"module_name\":\"prefix:middle/end\"}]}");
            settings.put("envConfig_ruleSetId","custom-rules");
            settings.put("envConfig_imageOrga","team-csb");
            model("model-custom",root,"1.0/example/custom.json",custom,Arrays.asList("api"),"",endpoint);
            model("model-custom-bad-rule",root,"1.0/example/custom.json",custom,Arrays.asList("api"),"",endpoint);
            settings.remove("envConfig_ruleSetId");
            model("model-csb-missing",root,"1.0/example/custom.json",custom,Arrays.asList("api"),"",endpoint);
        }
        } finally {
            service.stop(0);
        }
    }

    private static JSONObject classic(boolean slim) {
        JSONObject fixture = JSON.parseObject("{\"id\":\"classic-id\",\"name\":\"example\",\"version\":\"9\",\"origVersion\":\"9\",\"description\":\"保留\",\"kitting_type\":\"0\",\n             \"artifactory\":[{\"id\":\"A\",\"type\":\"package\",\"path\":\"/api/7/api.zip\",\"directory\":\"/release/\",\"pathname\":\"api.zip\",\n               \"tag_info\":\"Bundle&NZ\",\"checksum_sha256\":\"known\",\"path_type\":\"obs\"},\n               {\"id\":\"B\",\"type\":\"package\",\"path\":\"/other/7/other.zip\",\"directory\":\"/release/\",\"pathname\":\"other.zip\",\"tag_info\":\"Unknown\"}]}");
        if (slim) {
            fixture.put("download_mode", "slim");
            fixture.put("build_config", JSON.parseObject("{\"id\":\"reduce\",\"sources\":[]}"));
        }
        return fixture;
    }

    private static JSONObject subkit(boolean slim) {
        JSONObject fixture = JSON.parseObject("{\"id\":\"subkit\",\"name\":\"example\",\"version\":\"9\",\"origVersion\":\"9\",\"kitting_type\":\"1\",\"artifactory\":[{\"id\":\"sub-bin\",\"type\":\"package\",\"directory\":\"/release/\",\"path\":\"/api/7/weave.zip\",\"pathname\":\"weave.zip\",\"sub_kitting_name\":\"/edge/\"},{\"id\":\"sub-image\",\"type\":\"docker-image\",\"directory\":\"/release/\",\"path\":\"/api/7/core.tar\",\"pathname\":\"fixtures/core:7\",\"sub_kitting_name\":\"/edge/\"}]}");
        if (slim) {
            fixture.put("download_mode","slim");
            fixture.put("build_config",JSON.parseObject("{\"id\":\"unused\",\"sources\":[]}"));
        }
        return fixture;
    }

    private static JSONObject subkitBuild() {
        return JSON.parseObject("{\"ignoreds\":[],\"sources\":[{\"location\":{\"uri\":\"/build/target/images/core.tar\"},\"root\":{\"uri\":\"/edge/\"}}]}");
    }

    private static void model(String fixture, Path root, String key, JSONObject input, List<String> filters, String endpoint, String service) throws Exception {
        write(root, key, input);
        if (fixture.endsWith("-slim")) {
            write(root, "1.0/example/reduce/build.json", JSON.parseObject("{\"sources\":[],\"ignoreds\":[]}"));
            write(root, "1.0/example/reduce/target/build.json", JSON.parseObject("{\"sources\":[],\"ignoreds\":[]}"));
        }
        Class<?> configClass = type(MODEL + "config.ModelS3Config");
        Object config = type("KittingOracleModelConfig").getMethod("create",Path.class,String.class,String.class).invoke(null,root,endpoint,service);
        Object classic = make(MODEL + "service.project.resolve.classic.ProjectClassicResolver");
        Object leaf = make(MODEL + "service.project.resolve.heam.ProjectHeamBaseServiceKittingParser");
        Object nested = make(MODEL + "service.project.resolve.heam.ProjectHeamNestedKttingParser");
        Object dispatcher = make(MODEL + "service.project.resolve.ProjectKittingJsonDispatcher");
        Map<Class<?>,Object> beans = new HashMap<>();
        beans.put(classic.getClass(),classic); beans.put(leaf.getClass(),leaf); beans.put(nested.getClass(),nested);
        Capture rows = new Capture();
        for (Object parser : Arrays.asList(classic, leaf, nested)) {
            field(parser, "modelS3Config", config);
            field(parser, "exceutorCfg", (Executor) Runnable::run);
            field(parser, "projectVersionManagerDao", proxy(MODEL + "mapper.project.ProjectVersionManagerDao", rows.handler("Version")));
            field(parser, "projectPackageItemsDao", proxy(MODEL + "mapper.project.ProjectPackageItemsDao", rows.handler("Package")));
            String ruleField = parser == classic ? "projectPathRulesDao" : "rulesDao";
            field(parser, ruleField, proxy(MODEL + "mapper.project.ProjectPathRulesDao", (o,m,a) -> {
                if (fixture.contains("custom")) {
                    String selected = (String) a[0].getClass().getMethod("getRulesetid").invoke(a[0]);
                    if (!"custom-rules".equals(selected)) throw new AssertionError("CSB rule set: " + selected);
                }
                return Arrays.asList(rule(MODEL + "entity.project.ProjectPathRulesEntity",fixture));
            }));
        }
        field(dispatcher, "modelS3Config", configClass.cast(config));
        field(dispatcher, "exceutorCfg", (Executor) Runnable::run);
        field(dispatcher, "context", proxy("org.springframework.context.ApplicationContext", (o,m,a) -> beans.get(a[0])));
        Object request = JSON.parseObject("{\"projectId\":\"fixture\",\"version\":\"1.0\",\"jsonPath\":" + JSON.toJSONString(key) +
            ",\"serviceFilters\":" + JSON.toJSONString(filters) + "}", type(MODEL + "vo.project.ProjectManageVo"));
        try {
            Object result = dispatcher.getClass().getMethod("excute", request.getClass()).invoke(dispatcher, request);
            emit(fixture, result, rows);
        } catch (InvocationTargetException failure) {
            if (!fixture.endsWith("bad-rule") && !fixture.endsWith("missing")) throw failure;
            emit(fixture, Collections.singletonMap("error",failure.getCause().getMessage()), rows);
        }
    }

    private static void foundation(String fixture, Path root, boolean slim, String endpoint, boolean obs) throws Exception {
        Capture rows = new Capture();
        rows.duplicate = fixture.endsWith("duplicate");
        Object cfg = make(FOUNDATION + "config.CommonCfg");
        Object help = make(FOUNDATION + "config.CommonHelp");
        field(cfg, "commonHelp", help);
        field(cfg, "exceutorCfg", (Executor)Runnable::run);
        field(cfg, "projectVersionManagerMapper", proxy(FOUNDATION + "all.mapper.project.ProjectVersionManagerMapper", rows.handler("Version")));
        field(cfg, "projectPackageItemsMapper", proxy(FOUNDATION + "all.mapper.project.ProjectPackageItemsMapper", rows.handler("Package")));
        field(cfg, "projectCategoryMapper", proxy(FOUNDATION + "all.mapper.project.ProjectCategoryMapper", (o,m,a) -> Arrays.asList(
            JSON.parseObject("{\"projectcode\":\"category\",\"sourceOBS\":\"obs\",\"sourceBucket\":\"source\",\"rulesetid\":\"rules\"}", type(FOUNDATION + "all.dao.project.ProjectCategoryBo")))));
        field(help, "projectPathRulesMapper", proxy(FOUNDATION + "all.mapper.project.ProjectPathRulesMapper", (o,m,a) -> {
            String ruleClass = FOUNDATION + "all.dao.project.ProjectPathRulesBo";
            if ("foundation-subkit-slim".equals(fixture)) return Arrays.asList(rule(ruleClass, fixture), rule(ruleClass, "slim-fallback"));
            return Arrays.asList(rule(ruleClass,fixture));
        }));
        Class<?> cfgType = type(FOUNDATION + "all.dao.project.OBSConfigBo");
        Object fixtureStorage = JSON.parseObject("{\"id\":\"obs\",\"cachePath\":" + JSON.toJSONString(root.toString()+"/") + "}",cfgType);
        type("KittingOracleFoundationResolver").getMethod("authorizeFixtureStorage",cfgType,String.class).invoke(null,fixtureStorage,endpoint);
        field(help, "obsConfigMapper", proxy(FOUNDATION + "all.mapper.project.OBSConfigMapper", (o,m,a) -> Arrays.asList(fixtureStorage)));
        Object resolver = type("KittingOracleFoundationResolver").getConstructor(String.class).newInstance(endpoint);
        field(resolver, "commonCfg", cfg);
        Object req = proxy("javax.servlet.http.HttpServletRequest", (o,m,a) -> {
            switch (m.getName()) {
            case "getHeader": return "oracle-user";
            case "getHeaderNames":
            case "getParameterNames": return Collections.enumeration(Collections.emptyList());
            case "getParameterMap": return Collections.emptyMap();
            case "getInputStream": return new javax.servlet.ServletInputStream() {
                public int read() { return -1; }
                public boolean isFinished() { return true; }
                public boolean isReady() { return true; }
                public void setReadListener(javax.servlet.ReadListener listener) {}
            };
            default: return null;
            }
        });
        JSONObject input = fixture.contains("subkit") ? subkit(slim) : classic(slim);
        if (fixture.contains("custom")) {
            input = JSON.parseObject("{\"id\":\"custom\",\"name\":\"example\",\"version\":\"9\",\"origVersion\":\"9\",\"artifactory\":[{\"type\":\"docker-image\",\"path\":\"/api/7/api.tar\",\"directory\":\"/release/\",\"pathname\":\"fixtures/api:7\",\"tag_info\":\"Bundle&NZ\",\"module_name\":\"prefix:middle/end\"}]}");
        }
        if (fixture.equals("foundation-serial")) {
            com.alibaba.fastjson.JSONArray artifacts = new com.alibaba.fastjson.JSONArray();
            for (int index = 0; index < 12; index++) {
                JSONObject artifact = new JSONObject();
                artifact.put("id","serial-" + index);
                artifact.put("type","file");
                artifact.put("directory","/release/");
                artifact.put("path","/api/7/serial-" + index + ".txt");
                artifacts.add(artifact);
            }
            input.put("artifactory",artifacts);
        }
        input.put("projectcode","category");
        input.put("version","1.0");
        input.put("importType",obs ? "obs" : "local");
        if (obs) input.put("jsonPathOnObs","incoming/package.json");
        input.put("pathPrefix","source-prefix");
        input.put("jsonName","package.json");
        resolver.getClass().getMethod("init", JSONObject.class, type("javax.servlet.http.HttpServletRequest"), type("javax.servlet.http.HttpServletResponse")).invoke(resolver, input, req, null);
        resolver.getClass().getMethod("doBusiness").invoke(resolver);
        emit(fixture, resolver.getClass().getMethod("getResult").invoke(resolver), rows);
    }

    private static Object rule(String className, String fixture) throws Exception {
        JSONObject rule = new JSONObject();
        rule.put("name","Bundle");
        rule.put("obsRule","out/{slug}/");
        rule.put("swrRule","registry.example.test/{arch}/{slug}:v1");
        List<JSONObject> variables = new ArrayList<>();
        variables.add(variable("slug","path","package","/,1"));
        if (fixture.contains("custom")) {
            variables.add(variable("arch","arm_architecture","customize",""));
            variables.add(variable("release","origVersion","version",""));
            variables.add(variable("area",fixture.startsWith("foundation") ? "projectcode" : "imageOrga","project",""));
            variables.add(variable("segment","module_name","package",": /,1"));
            rule.put("obsRule","out/{area}/{arch}/{release}/{segment}/");
            rule.put("swrRule","registry.example.test/{area}/{arch}-{segment}:{release}");
            if (fixture.endsWith("bad-rule")) variables.get(3).put("splitrule","/,abc");
        }
        if (fixture.startsWith("heam-obs")) {
            rule.put("name","Base Image");
            rule.put("obsRule","base/{slug}/");
            rule.put("swrRule","");
        }
        if ("slim-fallback".equals(fixture)) {
            rule.put("name","K8S ARM Image");
            rule.put("obsRule","images/{slug}/");
            rule.put("swrRule","registry.example.test/team/core:{slug}");
        }
        rule.put("variable",JSON.toJSONString(variables));
        return JSON.toJavaObject(rule, type(className));
    }

    private static JSONObject variable(String name,String field,String scope,String split) {
        JSONObject variable = new JSONObject();
        variable.put("varname",name); variable.put("mapfield",field); variable.put("scope",scope); variable.put("splitrule",split);
        return variable;
    }

    private static void respond(com.sun.net.httpserver.HttpExchange exchange,int status,String contentType,String value) throws IOException {
        byte[] bytes=value.getBytes(StandardCharsets.UTF_8);
        exchange.getResponseHeaders().set("Content-Type",contentType);
        exchange.sendResponseHeaders(status,bytes.length);
        exchange.getResponseBody().write(bytes);
        exchange.close();
    }

    private static Map<String,String> query(String raw) throws IOException {
        Map<String,String> out = new HashMap<>();
        if (raw == null) return out;
        for (String field : raw.split("&")) {
            String[] parts=field.split("=",2);
            if (parts.length==2) out.put(URLDecoder.decode(parts[0],"UTF-8"),URLDecoder.decode(parts[1],"UTF-8"));
        }
        return out;
    }

    private static String listObjects(String prefix,String token) {
        String fields = "<IsTruncated>false</IsTruncated>";
        final String base = "1.0/heam-baseline/";
        if (base.equals(prefix) && token == null) {
            fields = "<IsTruncated>true</IsTruncated><NextContinuationToken>page-2</NextContinuationToken>"+
                "<CommonPrefixes><Prefix>" + base + "a-base/</Prefix></CommonPrefixes>";
        } else if (base.equals(prefix)) {
            fields += "<CommonPrefixes><Prefix>" + base + "b-missing/</Prefix></CommonPrefixes>"+
                "<CommonPrefixes><Prefix>" + base + "c-unrelated/</Prefix></CommonPrefixes>";
        } else if ((base+"a-base/").equals(prefix) || (base+"b-missing/").equals(prefix)) {
            fields += "<Contents><Key>"+prefix+"package.json</Key><LastModified>2025-01-01T00:00:00Z</LastModified><Size>7</Size></Contents>";
        }
        return "<ListBucketResult xmlns=\"http://s3.amazonaws.com/doc/2006-03-01/\">"+fields+"</ListBucketResult>";
    }

    private static Object proxy(String name, InvocationHandler call) throws Exception {
        Class<?> iface = type(name);
        return Proxy.newProxyInstance(iface.getClassLoader(), new Class<?>[]{iface}, call);
    }

    private static Class<?> type(String name) throws Exception { return Class.forName(name); }
    private static Object make(String name) throws Exception { return type(name).getConstructor().newInstance(); }

    private static void field(Object target, String name, Object value) throws Exception {
        for (Class<?> scope = target.getClass(); scope != null; scope = scope.getSuperclass()) {
            try {
                Field f = scope.getDeclaredField(name);
                f.setAccessible(true);
                f.set(target, value);
                return;
            } catch (NoSuchFieldException ignored) {}
        }
        throw new NoSuchFieldException(name);
    }

    private static void write(Path root, String key, Object value) throws Exception {
        Path p = root.resolve(key);
        Files.createDirectories(p.getParent());
        Files.write(p, JSON.toJSONString(value).getBytes(java.nio.charset.StandardCharsets.UTF_8));
    }

    private static void emit(String fixture, Object result, Capture rows) {
        Map<String,Object> output = new LinkedHashMap<>();
        output.put("response",result);
        output.put("items",rows.items);
        output.put("version",rows.version == null ? Collections.emptyMap() : rows.version);
        System.out.println("ORACLE " + fixture + " " + JSON.toJSONString(output));
    }

    private static final class Capture {
        Object version;
        boolean duplicate;
        List<?> items = Arrays.asList();

        InvocationHandler handler(String family) {
            return (o,m,a) -> {
                switch (m.getName()) {
                case "query": return duplicate && "Version".equals(family) ? Collections.singletonList(a[0]) : Collections.emptyList();
                case "insert": if ("Version".equals(family)) version = a[0]; return 1;
                case "insertBatch": items = new ArrayList<>((Collection<?>) a[0]); return items.size();
                case "delete": return 1;
                default: throw new UnsupportedOperationException(m.getName());
                }
            };
        }
    }
}
