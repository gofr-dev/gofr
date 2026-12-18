package kafka

import (
	"encoding/json"
	"fmt"
	"net"
	"strconv"

	"gofr.dev/pkg/gofr/datasource"
)

func (k *kafkaClient) Health() datasource.Health {
	health := datasource.Health{
		Status:  datasource.StatusDown,
		Details: make(map[string]any),
	}

	// Snapshot the readers *before* taking connMu. Subscribe holds k.mu and
	// then takes connMu inside getNewReader, so taking k.mu while holding
	// connMu here would be a lock-order inversion: a pending connMu writer
	// parks Subscribe's RLock, Subscribe still holds k.mu, and this probe
	// waits on k.mu while holding the connMu read the writer needs.
	readers := k.snapshotReaders()

	// Hold connMu across the rest of the health probe so reconnectAdmin
	// cannot swap and close the conn we are reading from underneath us.
	k.connMu.RLock()
	defer k.connMu.RUnlock()

	if k.conn == nil {
		health.Details[healthKeyError] = "invalid connection type"
		return health
	}

	k.conn.mu.RLock()
	defer k.conn.mu.RUnlock()

	brokerStatus, allDown := k.evaluateBrokerHealth()

	if !allDown {
		health.Status = datasource.StatusUp
	}

	health.Details["brokers"] = brokerStatus
	health.Details["backend"] = kafkaBackend
	health.Details["writer"] = k.getWriterStatsAsMap()
	health.Details["readers"] = k.getReaderStatsAsMap(readers)

	return health
}

func (k *kafkaClient) evaluateBrokerHealth() ([]map[string]any, bool) {
	var (
		statusList     = make([]map[string]any, 0)
		controllerAddr string
		allDown        = true
	)

	for _, conn := range k.conn.conns {
		if conn == nil {
			continue
		}

		status := checkBroker(conn, &controllerAddr)

		if status["status"] == brokerStatusUp {
			allDown = false
		}

		statusList = append(statusList, status)
	}

	return statusList, allDown
}

func checkBroker(conn Connection, controllerAddr *string) map[string]any {
	brokerAddr := conn.RemoteAddr().String()
	status := map[string]any{
		healthKeyBroker: brokerAddr,
		"status":        "DOWN",
		"isController":  false,
		healthKeyError:  nil,
	}

	_, err := conn.ReadPartitions()
	if err != nil {
		status[healthKeyError] = err.Error()
		return status
	}

	status["status"] = brokerStatusUp

	if *controllerAddr == "" {
		controller, err := conn.Controller()
		if err != nil {
			status[healthKeyError] = fmt.Sprintf("controller lookup failed: %v", err)
		} else if controller.Host != "" {
			*controllerAddr = net.JoinHostPort(controller.Host, strconv.Itoa(controller.Port))
		}
	}

	status["isController"] = brokerAddr == *controllerAddr

	return status
}

func (k *kafkaClient) getReaderStatsAsMap(readers []Reader) []any {
	readerStats := make([]any, 0, len(readers))

	for _, reader := range readers {
		var readerStat map[string]any
		if err := convertStructToMap(reader.Stats(), &readerStat); err != nil {
			k.logger.Errorf("kafka Reader Stats processing failed: %v", err)
			continue // Log the error but continue processing other readers
		}

		readerStats = append(readerStats, readerStat)
	}

	return readerStats
}

func (k *kafkaClient) getWriterStatsAsMap() map[string]any {
	writerStats := make(map[string]any)

	// A reconnect from Subscribe or Query sets the admin connection before
	// initialize has created the writer.
	if k.writer == nil {
		return writerStats
	}

	if err := convertStructToMap(k.writer.Stats(), &writerStats); err != nil {
		k.logger.Errorf("kafka Writer Stats processing failed: %v", err)

		return nil
	}

	return writerStats
}

// convertStructToMap tries to convert any struct to a map representation by first marshaling it to JSON, then unmarshaling into a map.
func convertStructToMap(input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}

	err = json.Unmarshal(body, &output)
	if err != nil {
		return err
	}

	return nil
}
