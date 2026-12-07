package legacyconfig.oracle;

import com.huawei.it.roma.liveops.bean.exception.CommonExceptionHandler;
import com.huawei.it.roma.liveops.model.commom.exception.GlobalExceptionHandler;
import com.huawei.it.roma.liveops.model.config.MyFastJsonConfig;
import com.huawei.it.roma.liveops.model.config.MybatisConfig;
import com.huawei.it.roma.liveops.model.controller.config.ConfigCfgController;
import com.huawei.it.roma.liveops.model.controller.config.ConfigCfgHistoryController;
import com.huawei.it.roma.liveops.model.controller.config.ConfigEnvController;
import com.huawei.it.roma.liveops.model.service.config.impl.ConfigCfgHistoryServiceImpl;
import com.huawei.it.roma.liveops.model.service.config.impl.ConfigCfgServiceImpl;
import com.huawei.it.roma.liveops.model.service.config.impl.ConfigEnvServiceImpl;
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
@MapperScan("com.huawei.it.roma.liveops.model.mapper.config")
@ComponentScan(
    basePackages = {"com.huawei.it.roma.liveops.model", "com.huawei.it.roma.liveops.bean"},
    useDefaultFilters = false,
    includeFilters = @ComponentScan.Filter(type = FilterType.ASSIGNABLE_TYPE, classes = {
        CommonExceptionHandler.class, GlobalExceptionHandler.class,
        MyFastJsonConfig.class, MybatisConfig.class,
        ConfigCfgController.class, ConfigCfgHistoryController.class, ConfigEnvController.class,
        ConfigCfgServiceImpl.class, ConfigCfgHistoryServiceImpl.class, ConfigEnvServiceImpl.class
    })
)
public class LegacyConfigOracle {
    public static void main(String[] args) {
        SpringApplication.run(LegacyConfigOracle.class, args);
    }
}
