package iso20022

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrStatusMalformed reports a pain.002 status report that cannot be parsed.
var ErrStatusMalformed = errors.New("iso20022: malformed status report")

const (
	statusReportNamespaceV10 = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.10"
	statusReportNamespaceV9  = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.09"
)

// StatusReport is one parsed pain.002 customer payment status report.
type StatusReport struct {
	MessageID         string
	CreatedAt         time.Time
	OriginalMessageID string
	OriginalMessage   string
	GroupStatus       string
	Transactions      []TransactionStatus
}

// TransactionStatus is one transaction-level status line.
type TransactionStatus struct {
	EndToEndID string
	Status     string
	Reason     string
	Amount     *InstructedAmount
}

// PaymentStatusReport and StatusTransaction name the same report and line for
// callers that spell the message out.
type PaymentStatusReport = StatusReport

// StatusTransaction is one transaction status line.
type StatusTransaction = TransactionStatus

type statusReportDocument struct {
	Report statusReportBody `xml:"CstmrPmtStsRpt"`
}

type statusReportBody struct {
	Header   statusReportHeader   `xml:"GrpHdr"`
	Original statusOriginalGroup  `xml:"OrgnlGrpInfAndSts"`
	Payments []statusPaymentGroup `xml:"OrgnlPmtInfAndSts"`
}

type statusReportHeader struct {
	MessageID string `xml:"MsgId"`
	CreatedAt string `xml:"CreDtTm"`
}

type statusOriginalGroup struct {
	MessageID   string   `xml:"OrgnlMsgId"`
	MessageName string   `xml:"OrgnlMsgNmId"`
	Status      []string `xml:"GrpSts"`
}

type statusPaymentGroup struct {
	PaymentInfoID string                   `xml:"OrgnlPmtInfId"`
	Transactions  []statusTransactionEntry `xml:"TxInfAndSts"`
}

type statusTransactionEntry struct {
	EndToEndID []string           `xml:"OrgnlEndToEndId"`
	Status     []string           `xml:"TxSts"`
	Amounts    []InstructedAmount `xml:"OrgnlTxRef>Amt>InstdAmt"`
	Reason     statusReasonChoice `xml:"StsRsnInf"`
}

type statusReasonChoice struct {
	Reason statusReasonCode `xml:"Rsn"`
}

type statusReasonCode struct {
	Code string `xml:"Cd"`
}

// ParseStatus reads one pain.002 customer payment status report. It is pure:
// it has no storage, clock or transport dependencies.
func ParseStatus(data []byte) (StatusReport, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return StatusReport{}, fmt.Errorf("%w: empty document", ErrStatusMalformed)
	}
	var doc statusReportDocument
	if err := decodeStatusDocument(trimmed, &doc); err != nil {
		return StatusReport{}, err
	}
	return buildStatusReport(doc.Report)
}

// ReadStatus reads one pain.002 customer payment status report. It is an alias
// for ParseStatus.
func ReadStatus(data []byte) (StatusReport, error) { return ParseStatus(data) }

// ReadStatusReport reads one pain.002 customer payment status report. It is an
// alias for ParseStatus.
func ReadStatusReport(data []byte) (StatusReport, error) { return ParseStatus(data) }

func decodeStatusDocument(data []byte, doc *statusReportDocument) error {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var root xml.StartElement
	for {
		token, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrStatusMalformed, err)
		}
		if start, ok := token.(xml.StartElement); ok {
			root = start
			break
		}
	}
	if root.Name.Local != "Document" || !statusNamespace(root.Name.Space) {
		return fmt.Errorf("%w: unexpected document element %q in namespace %q",
			ErrStatusMalformed, root.Name.Local, root.Name.Space)
	}
	if err := decoder.DecodeElement(doc, &root); err != nil {
		return fmt.Errorf("%w: %w", ErrStatusMalformed, err)
	}
	if err := checkStatusTrailing(decoder); err != nil {
		return err
	}
	return nil
}

func statusNamespace(space string) bool {
	return space == statusReportNamespaceV10 || space == statusReportNamespaceV9
}

func checkStatusTrailing(decoder *xml.Decoder) error {
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrStatusMalformed, err)
		}
		switch value := token.(type) {
		case xml.CharData:
			if strings.TrimSpace(string(value)) != "" {
				return fmt.Errorf("%w: trailing content after document", ErrStatusMalformed)
			}
		case xml.Comment, xml.ProcInst:
		default:
			return fmt.Errorf("%w: trailing content after document", ErrStatusMalformed)
		}
	}
}

func buildStatusReport(body statusReportBody) (StatusReport, error) {
	messageID := strings.TrimSpace(body.Header.MessageID)
	if messageID == "" {
		return StatusReport{}, fmt.Errorf("%w: message id is required", ErrStatusMalformed)
	}
	createdAt, err := parseStatusInstant(body.Header.CreatedAt)
	if err != nil {
		return StatusReport{}, err
	}
	originalID := strings.TrimSpace(body.Original.MessageID)
	if originalID == "" {
		return StatusReport{}, fmt.Errorf("%w: original message id is required", ErrStatusMalformed)
	}
	groupStatus := strings.ToUpper(singleStatusValue(body.Original.Status))
	if groupStatus == "" {
		return StatusReport{}, fmt.Errorf("%w: group status is required", ErrStatusMalformed)
	}
	report := StatusReport{
		MessageID: messageID, CreatedAt: createdAt,
		OriginalMessageID: originalID,
		OriginalMessage:   strings.TrimSpace(body.Original.MessageName),
		GroupStatus:       groupStatus,
	}
	for _, group := range body.Payments {
		entries, err := buildStatusTransactions(group.Transactions)
		if err != nil {
			return StatusReport{}, err
		}
		report.Transactions = append(report.Transactions, entries...)
	}
	return report, nil
}

func parseStatusInstant(raw string) (time.Time, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return time.Time{}, fmt.Errorf("%w: creation instant is required", ErrStatusMalformed)
	}
	instant, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: creation instant is invalid", ErrStatusMalformed)
	}
	return instant.UTC(), nil
}

func singleStatusValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

func buildStatusTransactions(entries []statusTransactionEntry) ([]TransactionStatus, error) {
	out := make([]TransactionStatus, 0, len(entries))
	for _, entry := range entries {
		endToEndID := singleStatusValue(entry.EndToEndID)
		status := strings.ToUpper(singleStatusValue(entry.Status))
		if endToEndID == "" || status == "" {
			return nil, fmt.Errorf("%w: transaction requires an end to end id and status", ErrStatusMalformed)
		}
		if len(entry.Amounts) > 1 {
			return nil, fmt.Errorf("%w: multiple instructed amounts", ErrStatusMalformed)
		}
		var amount *InstructedAmount
		if len(entry.Amounts) == 1 {
			amount = &entry.Amounts[0]
			amount.Value = strings.TrimSpace(amount.Value)
			amount.Currency = strings.TrimSpace(amount.Currency)
		}
		out = append(out, TransactionStatus{
			EndToEndID: endToEndID, Status: status,
			Reason: strings.TrimSpace(entry.Reason.Reason.Code), Amount: amount,
		})
	}
	return out, nil
}
