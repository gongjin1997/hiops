package legacydelivery.oracle;

import com.huawei.it.roma.liveops.bean.encrypt.ConfigChooseEncryptor;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployConfigController;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployParameterVersionController;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployServiceController;
import com.huawei.it.roma.liveops.model.controller.deploy.DeployServiceSpecificationController;
import com.huawei.it.roma.liveops.model.extern.csb.CsbGlobalParam;
import com.huawei.it.roma.liveops.model.extern.csb.CsbGlobalParamRest;
import com.huawei.it.roma.liveops.model.extern.iac.deploy.IacDeployFreshRest;
import com.huawei.it.roma.liveops.model.extern.iac.stack.IacStackListRest;
import com.huawei.it.roma.liveops.model.extern.iac.stack.StackInfo;
import com.huawei.it.roma.liveops.model.mapper.deploy.DeployProjectDao;
import com.huawei.it.roma.liveops.model.service.deploy.concurrent.ConcurrentControl;
import com.huawei.it.roma.liveops.model.service.deploy.dialing.DialingTestService;
import com.huawei.it.roma.liveops.model.service.deploy.executor.ParameterSingleExecutor;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployConfigServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployParameterServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployParameterVersionServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployServiceServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.impl.DeployServiceSpecificationServiceImpl;
import com.huawei.it.roma.liveops.model.service.deploy.init.DeployServiceInitService;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceProcessBusiness;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceSchedule;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceScheduleBusiness;
import com.huawei.it.roma.liveops.model.service.deploy.quartz.DeployServiceScheduleCtrl;
import com.huawei.it.roma.liveops.model.service.deploy.regular.DeployServiceRegular;
import com.huawei.it.roma.liveops.model.service.deploy.util.DeployParameterUtil;
import com.huawei.it.roma.liveops.model.service.deploy.util.DeployUtil;
import com.huawei.it.roma.liveops.model.service.deploy.util.DialingTestUtil;
import java.lang.reflect.Field;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import org.springframework.beans.factory.SmartInitializingSingleton;
import org.springframework.beans.factory.config.BeanFactoryPostProcessor;
import org.springframework.boot.SpringApplication;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Import;

@Configuration
@Import({DeliveryOracle.class, DeployConfigController.class, DeployConfigServiceImpl.class,
    DeployParameterVersionController.class, DeployParameterVersionServiceImpl.class, DeployParameterServiceImpl.class,
    DeployServiceController.class, DeployServiceSpecificationController.class, DeployServiceServiceImpl.class, DeployServiceInitService.class,
    DeployParameterUtil.class, DeployServiceRegular.class, DeployServiceSpecificationServiceImpl.class,
    ConcurrentControl.class, DeployServiceScheduleBusiness.class, ParameterSingleExecutor.class})
public class PreparationOracle {
    @Bean public static BeanFactoryPostProcessor boundedTestDependencies() {
        return factory -> {
            factory.registerSingleton("offlineCipher", new ConfigChooseEncryptor());
            factory.registerSingleton("offlineStacks", new IacStackListRest() {
                @Override public Map<String, StackInfo> queryPageStatus() { return Collections.emptyMap(); }
            });
            factory.registerSingleton("offlineStackRefresh", new IacDeployFreshRest());
            factory.registerSingleton("offlineGlobalParams", new CsbGlobalParamRest() {
                @Override public List<CsbGlobalParam> list(String key, String app, Boolean decrypt) { return Collections.emptyList(); }
            });
            factory.registerSingleton("unusedDialing", new DialingTestService());
            factory.registerSingleton("unusedDialingUtil", new DialingTestUtil());
            factory.registerSingleton("unusedExternalExecution", new DeployServiceProcessBusiness());
            factory.registerSingleton("testProjectReader", new DeployUtil());
            factory.registerSingleton("localScheduleState", new DeployServiceScheduleCtrl());
        };
    }

    @Bean public SmartInitializingSingleton useLocalFixtures(DeployUtil reader, DeployProjectDao projects,
        DeployServiceSchedule schedule, DeployServiceScheduleBusiness business, DeployServiceScheduleCtrl controller) {
        return () -> {
            wire(reader, "deployProjectDao", projects);
            wire(schedule, "deployServiceScheduleCtrl", controller);
            wire(schedule, "deployServiceScheduleBusiness", business);
        };
    }

    private static void wire(Object instance, String name, Object value) {
        try {
            Field field = instance.getClass().getDeclaredField(name);
            field.setAccessible(true);
            field.set(instance, value);
        } catch (ReflectiveOperationException err) {
            throw new IllegalStateException(err);
        }
    }

    public static void main(String[] args) {
        SpringApplication.run(PreparationOracle.class, args);
    }
}
