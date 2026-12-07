import java.io.InputStream;
import java.io.OutputStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;

import org.apache.poi.hssf.usermodel.HSSFWorkbook;
import org.apache.poi.ss.usermodel.Row;
import org.apache.poi.ss.usermodel.Sheet;

public class CMDBWorkbookOracle {
    public static void main(String[] args) throws Exception {
        Path target = Paths.get(args[1]);
        if (args[0].equals("create")) {
            try (HSSFWorkbook book = new HSSFWorkbook();
                 OutputStream file = Files.newOutputStream(target)) {
                Sheet sheet = book.createSheet("主机");
                String[][] rows = {
                    {"主机名称", "主机内网IP", "description"},
                    {"from-workbook", "192.0.2.55", "北京服务"},
                    {"from-workbook", "192.0.2.55", "北京服务"},
                };
                for (int i = 0; i < rows.length; ++i) {
                    Row row = sheet.createRow(i);
                    for (int col = 0; col < rows[i].length; ++col) {
                        row.createCell(col).setCellValue(rows[i][col]);
                    }
                }
                book.write(file);
            }
            return;
        }
        try (InputStream file = Files.newInputStream(target);
             HSSFWorkbook book = new HSSFWorkbook(file)) {
            Sheet sheet = book.getSheetAt(0);
            int count = 0;
            for (Row row : sheet) {
                if (row.getCell(0) != null && "from-workbook".equals(row.getCell(0).getStringCellValue())) {
                    if (!"192.0.2.55".equals(row.getCell(1).getStringCellValue()) ||
                        !"北京服务".equals(row.getCell(2).getStringCellValue())) {
                        throw new IllegalStateException("Go output lost public fixture values");
                    }
                    count++;
                }
            }
            if (count != 1) {
                throw new IllegalStateException("Expected one deduplicated host, got " + count);
            }
            System.out.println("POI accepted the Go BIFF workbook, Unicode text and deduplicated host.");
        }
    }
}
