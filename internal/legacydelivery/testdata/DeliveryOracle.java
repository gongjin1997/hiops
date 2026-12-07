package legacydelivery.oracle;

import com.huawei.it.roma.liveops.bean.exception.CommonExceptionHandler;
import com.huawei.it.roma.liveops.model.commom.exception.GlobalExceptionHandler;
import com.huawei.it.roma.liveops.model.config.MyFastJsonConfig;
import com.huawei.it.roma.liveops.model.config.MybatisConfig;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployProjectController;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployProgressController;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployProjectServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployProgressServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceSchedule;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceScheduleCtrl;
import com.huawei.it.roma.liveops.model.utils.ObsDownloadUtils;
import com.huawei.it.roma.liveops.model.config.ModelS3Config;
import com.huawei.it.roma.liveops.model.commom.bean.S3Config;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployServiceListController;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployServiceListServiceImpl;
import com.huawei.it.roma.liveops.model.extern.appdeploy.template.AppModelRest;
import com.huawei.it.roma.liveops.model.extern.appdeploy.util.LiveopsUtil;
import org.springframework.context.annotation.Bean;
import org.springframework.beans.factory.config.BeanFactoryPostProcessor;
import org.mybatis.spring.annotation.MapperScan;
import org.springframework.boot.SpringApplication;
import org.springframework.boot.SpringBootConfiguration;
import org.springframework.boot.autoconfigure.EnableAutoConfiguration;
import org.springframework.context.annotation.ComponentScan;
import org.springframework.context.annotation.FilterType;
import org.springframework.transaction.annotation.EnableTransactionManagement;

@SpringBootConfiguration
@EnableAutoConfiguration
@EnableTransactionManagement
@MapperScan("com.huawei.it.roma.liveops.model.mapper.deploy")
@ComponentScan(
    basePackages = {"com.huawei.it.roma.liveops.model", "com.huawei.it.roma.liveops.bean"},
    useDefaultFilters = false,
    includeFilters = @ComponentScan.Filter(type = FilterType.ASSIGNABLE_TYPE, classes = {
        CommonExceptionHandler.class, GlobalExceptionHandler.class,
        MyFastJsonConfig.class, MybatisConfig.class,
        DeployServiceListController.class, DeployServiceListServiceImpl.class, AppModelRest.class, LiveopsUtil.class,
        DeployProjectController.class, DeployProgressController.class, DeployProjectServiceImpl.class, DeployProgressServiceImpl.class
    })
)
public class DeliveryOracle {
    @Bean public static BeanFactoryPostProcessor offlineDependencies() {
        return factory -> {
            try {
                DeployServiceSchedule schedule = DeployServiceSchedule.class.getDeclaredConstructor().newInstance();
                java.lang.reflect.Field ctrl = DeployServiceSchedule.class.getDeclaredField("deployServiceScheduleCtrl");
                ctrl.setAccessible(true);
                ctrl.set(schedule, DeployServiceScheduleCtrl.class.getDeclaredConstructor().newInstance());
                factory.registerSingleton("releaseProjectSchedule", schedule);
                ObsDownloadUtils download = new ObsDownloadUtils();
                ModelS3Config origin = new ModelS3Config() {
                    @Override public S3Config getConfig() {
                        S3Config cfg = new S3Config();
                        cfg.setHost(System.getenv("ORACLE_OBJECT_ENDPOINT"));
                        cfg.setBucket("projects"); cfg.setAccessKey("fixture-id"); cfg.setSecretKey("fixture-secret");
                        return cfg;
                    }
                };
                java.lang.reflect.Field storage = ObsDownloadUtils.class.getDeclaredField("modelS3Config");
                storage.setAccessible(true); storage.set(download, origin);
                java.lang.reflect.Field folder = ObsDownloadUtils.class.getDeclaredField("downloadFolder");
                folder.setAccessible(true); folder.set(download, System.getProperty("user.dir") + "/");
                factory.registerSingleton("releaseObsDownload", download);
            } catch (ReflectiveOperationException err) { throw new IllegalStateException(err); }
        };
    }
    public static void main(String[] args) {
        SpringApplication.run(DeliveryOracle.class, args);
    }
}
