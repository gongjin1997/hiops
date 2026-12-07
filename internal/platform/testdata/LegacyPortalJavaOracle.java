import com.alibaba.fastjson.JSONObject;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.huawei.it.roma.iam.common.util.FoundationUserUtil;
import com.huawei.it.roma.iam.common.util.LoginTypeUtil;
import com.huawei.it.roma.iam.common.util.LoginUserUtil;
import com.huawei.it.roma.iam.common.util.PasswordIaeUtil;
import com.huawei.it.roma.iam.common.util.PasswordRsaUtil;
import com.huawei.it.roma.iam.common.util.UserSessionUtil;
import com.huawei.it.roma.iam.config.error.GlobalExceptionHandler;
import com.huawei.it.roma.iam.config.filter.instance.SsoRomaFilter;
import com.huawei.it.roma.iam.config.filter.user.HisLoginUserRestImpl;
import com.huawei.it.roma.iam.config.filter.user.RomaLoginUserRestImpl;
import com.huawei.it.roma.iam.domain.adapter.iam.adapter.web.controller.FoundationContextController;
import com.huawei.it.roma.iam.domain.adapter.iam.adapter.web.controller.IamContextController;
import com.huawei.it.roma.iam.domain.adapter.iam.adapter.web.controller.IamSsoController;
import com.huawei.it.roma.iam.domain.adapter.iam.application.service.IamCommonService;
import com.huawei.it.roma.iam.domain.adapter.iam.application.service.impl.IamRomaServiceImpl;
import com.huawei.it.roma.iam.domain.adapter.iam.common.util.IamPublicAppUtil;
import com.huawei.it.roma.iam.domain.adapter.iam.common.util.IamUserAppChooseUtil;
import com.huawei.it.roma.iam.domain.adapter.system.menu.adapter.web.controller.MenuAdapterController;
import com.huawei.it.roma.iam.domain.adapter.system.menu.domain.business.MenuAdapterBusiness;
import com.huawei.it.roma.iam.domain.kernel.appcenter.app.domain.model.App;
import com.huawei.it.roma.iam.domain.kernel.system.i18n.adapter.code.I18nTool;
import com.huawei.it.roma.iam.domain.kernel.system.menu.adapter.code.MenuTool;
import com.huawei.it.roma.iam.domain.kernel.system.menu.domain.model.Menu;
import com.huawei.it.roma.iam.domain.kernel.system.perm.adapter.code.PermTool;
import com.huawei.it.roma.iam.domain.kernel.system.perm.domain.model.Perm;
import com.huawei.it.roma.iam.domain.kernel.system.perm.common.setting.PermSetting;
import com.huawei.it.roma.iam.domain.kernel.system.perm.common.util.PermSettingUtil;
import com.huawei.it.roma.iam.domain.kernel.system.role.adapter.code.RoleTool;
import com.huawei.it.roma.iam.domain.kernel.system.role.common.util.RoleToolUtil;
import com.huawei.it.roma.iam.domain.kernel.system.role.domain.model.Role;
import com.huawei.it.roma.iam.domain.kernel.system.user.adapter.code.UserTool;
import com.huawei.it.roma.iam.domain.kernel.system.user.domain.model.User;
import com.huawei.it.roma.iam.domain.login.adapter.web.controller.LoginController;
import com.huawei.it.roma.iam.domain.login.application.service.LoginService;
import com.huawei.it.roma.iam.domain.login.application.service.impl.LogoutRomaServiceImpl;
import com.huawei.it.roma.iam.domain.login.common.util.LogoutChooseUtil;
import com.huawei.it.roma.iam.domain.login.domain.business.SessionBusiness;
import com.huawei.it.roma.iam.domain.login.domain.session.ISessionStoreService;
import com.huawei.it.roma.sso.common.dto.UserDto;
import org.springframework.mock.web.MockHttpServletResponse;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.request.MockHttpServletRequestBuilder;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import javax.crypto.Cipher;
import javax.servlet.http.Cookie;
import javax.servlet.http.HttpServletRequest;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.security.KeyPair;
import java.security.KeyPairGenerator;
import java.sql.Timestamp;
import java.util.*;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;

public class LegacyPortalJavaOracle {
    static final ObjectMapper JSON = new ObjectMapper();
    static final String PASSWORD = "FixtureReader123!";
    static final String NEXT_PASSWORD = "FixtureNextReader124!";
    static final String APP_CODE = "fixture-app";
    static MockMvc mvc;
    static int cases = 0;

    public static void main(String[] args) throws Exception {
        KeyPairGenerator generator = KeyPairGenerator.getInstance("RSA");
        generator.initialize(2048);
        KeyPair key = generator.generateKeyPair();
        inject(PasswordRsaUtil.class, null, "rsaPrivateKey", key.getPrivate());

        Map<String, Map<String, Object>> sessionMap = new HashMap<>();
        SessionBusiness sessions = new SessionBusiness();
        inject(sessions, "sessionExpireTime", 240);
        inject(sessions, "sessionStoreService", new ISessionStoreService() {
            public void hmset(String id, Map<String, Object> state) { sessionMap.put(id, new HashMap<>(state)); }
            public Map<String, Object> hgetAll(String id) { return sessionMap.get(id); }
            public void expire(String id, int seconds) {}
            public void del(String id) { sessionMap.remove(id); }
        });
        User reader = new User();
        reader.setId("fixture-reader");
        reader.setCode("reader");
        reader.setName("测试读者");
        reader.setPassword(PasswordIaeUtil.encrypt(PASSWORD));
        reader.setStatus(1);
        reader.setCreatedDate(new Timestamp(System.currentTimeMillis() - 30000));
        reader.setPsUpdatedDate(new Timestamp(System.currentTimeMillis()));
        UserTool users = new UserTool() {
            public User getUserPassword(String name) { return name.equals("reader") ? reader : null; }
            public int updateUserPassword(String name, String password) {
                reader.setPassword(password);
                return 1;
            }
        };
        Role common = new Role();
        common.setId(2);
        common.setCode("COMMON");
        common.setName("user");
        RoleToolUtil roleTool = new RoleToolUtil();
        inject(roleTool, "roleTool", new RoleTool() {
            public List<Role> getListByUserId(String id) { return Collections.singletonList(common); }
        });
        roleTool.init();
        LoginService login = new LoginService();
        inject(login, "userTool", users);
        inject(login, "sessionBusiness", sessions);
        inject(login, "ssoDomain", "");
        inject(login, "enterpriseId", "88888888888888888888888888888888");
        inject(login, "failCheck", "0");
        inject(login, "verifyCode", "off");

        RomaLoginUserRestImpl roma = new RomaLoginUserRestImpl();
        inject(roma, "sessionBusinessRoma", sessions);
        UserSessionUtil userSessionUtil = new UserSessionUtil();
        inject(userSessionUtil, "sessionBusiness", sessions);
        inject(roma, "userSessionUtilRoma", userSessionUtil);
        LoginUserUtil loginUserUtil = new LoginUserUtil();
        inject(loginUserUtil, "romaLoginUserRest", roma);
        inject(loginUserUtil, "environmentCode", "roma");
        loginUserUtil.init();
        LoginTypeUtil loginTypeUtil = new LoginTypeUtil();
        inject(loginTypeUtil, "environment", "roma");
        loginTypeUtil.init();
        FoundationUserUtil foundation = new FoundationUserUtil();
        inject(foundation, "romaLoginUserRest", roma);
        inject(foundation, "hisLoginUserRest", new HisLoginUserRestImpl());
        LogoutRomaServiceImpl logout = new LogoutRomaServiceImpl();
        inject(logout, "romaLoginUserRestImpl", roma);
        LogoutChooseUtil logoutChoose = new LogoutChooseUtil();
        inject(logoutChoose, "logoutRomaServiceImpl", logout);
        logoutChoose.init();

        IamRomaServiceImpl applications = new IamRomaServiceImpl() {
            public UserDto user(HttpServletRequest request) { return roma.queryUserDto(request); }
            public List<JSONObject> getLoginUserAppsRolesList(HttpServletRequest request, String user, String appKey) {
                if (appKey != null && !APP_CODE.contains(appKey)) return Collections.emptyList();
                App app = new App();
                app.setId(100);
                app.setCode(APP_CODE);
                app.setName("Fixture app");
                app.setStatus(1);
                JSONObject row = IamPublicAppUtil.initAppJosn(app);
                JSONObject role = new JSONObject();
                role.put("roleCode", "COMMON");
                role.put("roleName", "用户");
                row.put("roleList", Collections.singletonList(role));
                return Collections.singletonList(row);
            }
        };
        IamUserAppChooseUtil chooseApp = new IamUserAppChooseUtil();
        inject(chooseApp, "iamRomaServiceImpl", applications);
        chooseApp.init();

        LoginController loginController = new LoginController();
        inject(loginController, "loginService", login);
        inject(loginController, "foundationUserUtil", foundation);
        inject(loginController, "logoutRomaServiceImpl", logout);
        FoundationContextController foundationController = new FoundationContextController();
        inject(foundationController, "foundationUserUtil", foundation);
        inject(foundationController, "iamRomaServiceImpl", applications);
        IamCommonService commonService = new IamCommonService();
        inject(commonService, "sessionBusiness", sessions);
        IamSsoController ssoController = new IamSsoController();
        inject(ssoController, "iamCommonService", commonService);
        MenuAdapterController menuController = new MenuAdapterController();
        MenuAdapterBusiness menu = new MenuAdapterBusiness();
        inject(PermSettingUtil.class, null, "instance", new PermSetting());
        inject(menu, "menuTool", new MenuTool() {
            public List<Menu> selectAllTree() { return Arrays.asList(menu(51, "menu.default.perm"), menu(3, "menu.admin.perm")); }
        });
        inject(menu, "i18nTool", new I18nTool() {
            public String getValue(String code, String language) { return language; }
        });
        inject(menu, "permTool", new PermTool() {
            public List<Perm> getRolePermList(String code) {
                Perm p = new Perm();
                p.setCode("menu.default.perm");
                return Collections.singletonList(p);
            }
        });
        inject(menuController, "menuAdapterBusiness", menu);
        mvc = MockMvcBuilders.standaloneSetup(loginController, foundationController, new IamContextController(), ssoController, menuController)
            .setControllerAdvice(new GlobalExceptionHandler())
            .addFilters(new SsoRomaFilter("*/iam/*;*/sso/*;*/foundation/*;", roma)).build();

        MockHttpServletResponse check = send(post("/sso/checkcode").accept("application/json"), 200);
        same("1013", body(check));
        System.out.println("ORACLE checkcode content-type: " + check.getContentType());
        same("N", body(send(get("/sso/verifyCode/need").param("userName", "reader"), 200)));
        same("", body(send(get("/sso/user"), 401)));
        same(401, json(send(get("/foundation/user"), 401)).path("status").asInt());
        same(401, json(send(get("/foundation/apps"), 401)).path("status").asInt());
        same(401, json(send(get("/user"), 401)).path("status").asInt());
        same(401, json(send(get("/apps"), 401)).path("status").asInt());
        same(401, json(send(post("/api/default/menu/root"), 401)).path("status").asInt());
        same("1001", json(send(request("/sso/login", JSON.writeValueAsString(Collections.singletonMap("userName","reader"))), 500)).path("code").asText());
        JsonNode wrong = json(send(request("/sso/login", loginBody(key, "WrongPassword123!")), 200));
        same("1011", wrong.path("code").asText());
        same(false, wrong.path("success").asBoolean(true));
        same("1011", json(send(request("/sso/login", loginBody(key, PASSWORD).replace("reader","unknown")), 200)).path("code").asText());

        MockHttpServletResponse loggedIn = send(request("/sso/login", loginBody(key, PASSWORD)), 200);
        JsonNode success = json(loggedIn);
        same("0000", success.path("code").asText());
        same(true, success.path("success").asBoolean());
        Cookie[] cookies = loggedIn.getCookies();
        same(4, cookies.length);
        JsonNode user = success.path("userDto");
        System.out.println("ORACLE login user keys: " + keys(user));
        same("fixture-reader", user.path("userId").asText());
        same("reader", user.path("userName").asText());
        same("测试读者", user.path("userAlias").asText());
        same("foundation", user.path("loginType").asText());
        same("COMMON", user.path("roleList").get(0).path("roleCode").asText());
        same(32, user.path("sid").asText().length());
        for (String path : Arrays.asList("/user", "/foundation/user", "/sso/user")) {
            JsonNode current = json(send(get(path).cookie(cookies), 200));
            same(user.path("sid").asText(), current.path("sid").asText());
            System.out.println("ORACLE " + path + " user keys: " + keys(current));
        }
        same(APP_CODE, json(send(get("/apps").cookie(cookies), 200)).get(0).path("appId").asText());
        same(100, json(send(get("/foundation/apps").cookie(cookies), 200)).get(0).path("appOid").asInt());
        same(0, json(send(get("/foundation/apps").cookie(cookies).param("appKey", "missing"), 200)).size());
        JsonNode menus = json(send(post("/api/default/menu/root").cookie(cookies).cookie(new Cookie("_ROMA_LANG", "en_US")), 200));
        same(1, menus.path("menuItemList").size());
        same(51, menus.path("menuItemList").get(0).path("menuItemOid").asInt());
        same("en-US", menus.path("menuItemList").get(0).path("label").asText());
        same("1011", json(send(request("/sso/updateuser", updateBody(key, "WrongPassword123!", NEXT_PASSWORD)), 200)).path("code").asText());
        same("0000", json(send(request("/sso/updateuser", updateBody(key, PASSWORD, NEXT_PASSWORD)), 200)).path("code").asText());
        same("1011", json(send(request("/sso/login", loginBody(key, PASSWORD)), 200)).path("code").asText());
        MockHttpServletResponse relogin = send(request("/sso/login", loginBody(key, NEXT_PASSWORD)), 200);
        same("0000", json(relogin).path("code").asText());
        same("OK", body(send(get("/foundation/user/logout").cookie(relogin.getCookies()), 200)));
        same(401, json(send(get("/foundation/user").cookie(relogin.getCookies()), 401)).path("status").asInt());
        same("OK", body(send(get("/user/logout").cookie(cookies), 200)));
        same(401, json(send(get("/user").cookie(cookies), 401)).path("status").asInt());
        System.out.println("ORACLE PASS: " + cases + " HTTP controller cases");
    }

    static Set<String> keys(JsonNode value) {
        Set<String> keys = new TreeSet<>();
        value.fieldNames().forEachRemaining(keys::add);
        return keys;
    }

    static Menu menu(int id, String permission) {
        Menu row = new Menu();
        row.setId(id);
        row.setParentId(-1);
        row.setI18nKey("fixture.menu");
        row.setPermission(permission);
        row.setStatus(1);
        return row;
    }

    static void same(Object expected, Object actual) {
        if (!Objects.equals(expected, actual)) throw new AssertionError("expected " + expected + ", got " + actual);
    }

    static MockHttpServletRequestBuilder request(String path, String body) {
        return post(path).contentType("application/json").content(body);
    }

    static MockHttpServletResponse send(MockHttpServletRequestBuilder request, int status) throws Exception {
        request.with(r -> { r.setServletPath(r.getRequestURI()); return r; });
        MockHttpServletResponse res = mvc.perform(request).andReturn().getResponse();
        same(status, res.getStatus());
        cases++;
        return res;
    }

    static String body(MockHttpServletResponse res) throws Exception {
        return res.getContentAsString(StandardCharsets.UTF_8);
    }

    static JsonNode json(MockHttpServletResponse res) throws Exception {
        return JSON.readTree(body(res));
    }

    static String loginBody(KeyPair key, String password) throws Exception {
        return "{\"userName\":\"reader\",\"password\":\"" + encrypt(key, password) + "\",\"verifyCode\":\"\",\"codeId\":\"100\"}";
    }

    static String updateBody(KeyPair key, String oldPassword, String newPassword) throws Exception {
        return "{\"userName\":\"reader\",\"passwordOld\":\"" + encrypt(key, oldPassword) + "\",\"password\":\"" + encrypt(key, newPassword) + "\"}";
    }

    static String encrypt(KeyPair key, String password) throws Exception {
        Cipher cipher = Cipher.getInstance("RSA/ECB/PKCS1Padding");
        cipher.init(Cipher.ENCRYPT_MODE, key.getPublic());
        return Base64.getEncoder().encodeToString(cipher.doFinal(password.getBytes(StandardCharsets.UTF_8)));
    }

    static void inject(Object obj, String name, Object value) throws Exception {
        inject(obj.getClass(), obj, name, value);
    }

    static void inject(Class<?> type, Object obj, String name, Object value) throws Exception {
        Field field = type.getDeclaredField(name);
        field.setAccessible(true);
        field.set(obj, value);
    }
}
