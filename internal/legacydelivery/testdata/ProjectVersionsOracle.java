package legacydelivery.oracle;

import com.huawei.it.roma.liveops.deploy.common.basic.exception.ServerException;
import com.huawei.it.roma.liveops.model.commom.bean.S3Config;
import com.huawei.it.roma.liveops.model.commom.exception.GlobalExceptionHandler;
import com.huawei.it.roma.liveops.model.config.ModelS3Config;
import com.huawei.it.roma.liveops.model.controller.deploy.TemplateDownloadController;
import com.huawei.it.roma.liveops.model.controller.project.ProjectManageController;
import com.huawei.it.roma.liveops.model.extern.iac.obs.IacObsListRest;
import com.huawei.it.roma.liveops.model.service.deploy.impl.TemplateDownloadServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.util.DeployUtil;
import com.huawei.it.roma.liveops.model.service.project.move.ProjectItemsAutoMover;
import com.huawei.it.roma.liveops.model.vo.project.ProjectParamConfig;
import com.huawei.it.roma.liveops.model.vo.project.SFSConfigVO;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Paths;
import org.apache.catalina.Context;
import org.apache.catalina.startup.Tomcat;
import org.springframework.context.annotation.Configuration;
import org.springframework.web.context.support.AnnotationConfigWebApplicationContext;
import org.springframework.web.servlet.DispatcherServlet;
import org.springframework.web.servlet.config.annotation.EnableWebMvc;

// Use the published project controller, mover, directory reader, signer and
// result envelope. Only deployment configuration is supplied by this fixture.
public class ProjectVersionsOracle {
    @Configuration
    @EnableWebMvc
    public static class MVC {}

    private static void set(Object instance, String fieldName, Object value) throws Exception {
        Field field = instance.getClass().getDeclaredField(fieldName);
        field.setAccessible(true);
        field.set(instance, value);
    }

    private static void register(Tomcat http, String contextPath, String dir, ModelS3Config source) throws Exception {
        ProjectItemsAutoMover mover = new ProjectItemsAutoMover();
        set(mover, "modelS3Config", source);
        ProjectManageController controller = new ProjectManageController();
        set(controller, "projectMover", mover);
        DeployUtil deployment = new DeployUtil();
        set(deployment, "modelS3Config", source);
        TemplateDownloadServiceImpl download = new TemplateDownloadServiceImpl();
        set(download, "modelS3Config", source);
        set(download, "deployUtil", deployment);
        IacObsListRest objectList = new IacObsListRest();
        set(objectList, "modelS3Config", source);
        set(download, "iacObsListRest", objectList);
        TemplateDownloadController templates = new TemplateDownloadController();
        set(templates, "templateDownloadService", download);
        AnnotationConfigWebApplicationContext web = new AnnotationConfigWebApplicationContext();
        web.addBeanFactoryPostProcessor(factory -> {
            factory.registerSingleton("projectManageController", controller);
            factory.registerSingleton("templateDownloadController", templates);
            factory.registerSingleton("globalExceptionHandler", new GlobalExceptionHandler());
        });
        web.register(MVC.class);

        Context context = http.addContext(contextPath, dir);
        Tomcat.addServlet(context, "versions", new DispatcherServlet(web)).setLoadOnStartup(1);
        context.addServletMappingDecoded("/", "versions");
    }

    public static void main(String[] args) throws Exception {
        Tomcat http = new Tomcat();
        http.setBaseDir(args[0]);
        http.setPort(0);
        http.getConnector().setProperty("address", "127.0.0.1");
        register(http, "/sfs/liveops/model/api", args[0], new ModelS3Config() {
            @Override public String getStorageType() { return "SFS"; }
            @Override public String getMountDirPath() { return args[1]; }
            @Override public ProjectParamConfig getProjectParamConfig() {
                ProjectParamConfig cfg = new ProjectParamConfig();
                cfg.setStorageType("SFS");
                cfg.setSourceDirPath(args[1]);
                cfg.setMountDirPath(args[1]);
                return cfg;
            }
            @Override public SFSConfigVO getSFSConfig() {
                SFSConfigVO cfg = new SFSConfigVO();
                cfg.setSourceDirPath(args[1]);
                return cfg;
            }
        });
        register(http, "/obs/liveops/model/api", args[0], new ModelS3Config() {
            @Override public String getStorageType() { return "OBS"; }
            @Override public S3Config getConfig() {
                S3Config cfg = new S3Config();
                cfg.setHost("http://127.0.0.1:" + Integer.parseInt(args[2]));
                cfg.setAccessKey("fixture-key");
                cfg.setSecretKey("fixture-only");
                return cfg;
            }
            @Override public ProjectParamConfig getProjectParamConfig() {
                ProjectParamConfig cfg = new ProjectParamConfig();
                cfg.setStorageType("OBS");
                cfg.setHost("http://127.0.0.1:" + Integer.parseInt(args[2]));
                cfg.setSourceBucket("fixture-source");
                cfg.setTargetBucket("fixture-target");
                cfg.setAccessKey("fixture-key");
                cfg.setSecretAccesskey("fixture-only");
                return cfg;
            }
        });
        register(http, "/missing/liveops/model/api", args[0], new ModelS3Config() {
            @Override public String getStorageType() { return "OBS"; }
            @Override public S3Config getConfig() {
                throw new ServerException("缺少全局配置参数：Global.obs-endpoint");
            }
            @Override public ProjectParamConfig getProjectParamConfig() {
                throw new ServerException("缺少全局配置参数：envConfig_cachePath");
            }
        });
        http.start();
        Files.write(Paths.get(args[3]), Integer.toString(http.getConnector().getLocalPort())
                .getBytes(StandardCharsets.US_ASCII));
        http.getServer().await();
    }
}
